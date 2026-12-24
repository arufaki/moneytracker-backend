package services

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

// ErrStorageNotConfigured dikembalikan bila env R2 belum lengkap.
// Controller memetakannya ke 503; profil pengguna tidak berubah.
var ErrStorageNotConfigured = errors.New("penyimpanan foto belum dikonfigurasi")

// AvatarStore adalah abstraksi penyimpanan objek avatar agar service
// bisa dites tanpa R2 asli.
type AvatarStore interface {
	// PutAvatar mengunggah JPEG dan mengembalikan URL publiknya.
	PutAvatar(ctx context.Context, userID uint, jpegData []byte) (string, error)
	// DeleteByPublicURL menghapus objek lama secara best-effort. URL yang
	// tidak cocok dengan base URL/prefix kita diabaikan (bukan error).
	DeleteByPublicURL(ctx context.Context, publicURL string) error
}

// R2Config dibaca dari environment. Secret tidak pernah di-log atau
// dikembalikan ke klien.
type R2Config struct {
	AccountID       string
	AccessKeyID     string
	SecretAccessKey string
	Bucket          string
	PublicBaseURL   string
}

func R2ConfigFromEnv() R2Config {
	return R2Config{
		AccountID:       strings.TrimSpace(os.Getenv("R2_ACCOUNT_ID")),
		AccessKeyID:     strings.TrimSpace(os.Getenv("R2_ACCESS_KEY_ID")),
		SecretAccessKey: strings.TrimSpace(os.Getenv("R2_SECRET_ACCESS_KEY")),
		Bucket:          strings.TrimSpace(os.Getenv("R2_BUCKET")),
		PublicBaseURL:   strings.TrimSpace(os.Getenv("R2_PUBLIC_BASE_URL")),
	}
}

func (c R2Config) Configured() bool {
	if c.AccountID == "" || c.AccessKeyID == "" || c.SecretAccessKey == "" ||
		c.Bucket == "" || c.PublicBaseURL == "" {
		return false
	}
	u, err := url.Parse(c.PublicBaseURL)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	// Avatar URLs are loaded by the browser as images: plain http would
	// be mixed content and MITM-swappable. Allow http only for local
	// development hosts.
	if u.Scheme == "https" {
		return true
	}
	host := u.Hostname()
	return u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1")
}

// r2Store berbicara ke Cloudflare R2 lewat S3 API dengan AWS Signature
// Version 4 yang diimplementasikan memakai stdlib saja (tanpa AWS SDK).
// Endpoint: https://<account_id>.r2.cloudflarestorage.com, region "auto".
type r2Store struct {
	cfg    R2Config
	client *http.Client
	now    func() time.Time
	// endpoint menimpa endpoint R2 default; hanya untuk tes.
	endpoint string
}

func NewR2Store(cfg R2Config) AvatarStore {
	return &r2Store{
		cfg: cfg,
		client: &http.Client{
			Timeout: 15 * time.Second,
			// Never follow redirects with a signed request: the
			// Authorization header must not leak to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		now: time.Now,
	}
}

func (s *r2Store) PutAvatar(ctx context.Context, userID uint, jpegData []byte) (string, error) {
	if !s.cfg.Configured() {
		return "", ErrStorageNotConfigured
	}
	key, err := newAvatarKey(userID)
	if err != nil {
		return "", err
	}
	// Fixed safe metadata regardless of what the client uploaded: the
	// body is always our re-encoded JPEG. Note the S3 API cannot set
	// X-Content-Type-Options per object (only content-* metadata and
	// x-amz-meta-* user metadata, which R2 does not emit as response
	// headers); that header needs a Cloudflare custom-domain transform
	// rule in front of the bucket.
	headers := map[string]string{
		"Content-Type":        "image/jpeg",
		"Content-Disposition": "inline",
		"Cache-Control":       "public, max-age=31536000, immutable",
	}
	if err := s.doSigned(ctx, http.MethodPut, key, jpegData, headers); err != nil {
		return "", err
	}
	return joinPublicURL(s.cfg.PublicBaseURL, key), nil
}

func (s *r2Store) DeleteByPublicURL(ctx context.Context, publicURL string) error {
	if publicURL == "" {
		return nil
	}
	if !s.cfg.Configured() {
		return ErrStorageNotConfigured
	}
	key, ok := s.keyFromPublicURL(publicURL)
	if !ok {
		// Bukan objek kita (base/prefix beda): jangan hapus apa pun.
		return nil
	}
	return s.doSigned(ctx, http.MethodDelete, key, nil, nil)
}

// keyFromPublicURL hanya menerima URL di bawah PublicBaseURL dengan
// prefix avatars/, supaya URL asing di DB tidak bisa memicu penghapusan
// objek lain di bucket.
func (s *r2Store) keyFromPublicURL(publicURL string) (string, bool) {
	base := strings.TrimRight(s.cfg.PublicBaseURL, "/")
	if !strings.HasPrefix(publicURL, base+"/") {
		return "", false
	}
	key := strings.TrimPrefix(publicURL, base+"/")
	if unescaped, err := url.PathUnescape(key); err == nil {
		key = unescaped
	}
	if !strings.HasPrefix(key, "avatars/") || strings.Contains(key, "..") {
		return "", false
	}
	return key, true
}

func joinPublicURL(base, key string) string {
	return strings.TrimRight(base, "/") + "/" + key
}

// newAvatarKey: nama acak 128-bit dari crypto/rand, tidak bisa ditebak
// atau dienumerasi dari user ID.
func newAvatarKey(userID uint) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate avatar key: %w", err)
	}
	return fmt.Sprintf("avatars/%d/%s.jpg", userID, hex.EncodeToString(b[:])), nil
}

func (s *r2Store) doSigned(ctx context.Context, method, key string, body []byte, headers map[string]string) error {
	base := s.endpoint
	if base == "" {
		base = fmt.Sprintf("https://%s.r2.cloudflarestorage.com", s.cfg.AccountID)
	}
	endpoint := fmt.Sprintf("%s/%s/%s", strings.TrimRight(base, "/"), s.cfg.Bucket, escapeKeyPath(key))

	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	s.signRequest(req, body, s.now().UTC())

	resp, err := s.client.Do(req)
	if err != nil {
		// Jangan sertakan URL bertanda tangan/secret; error transport cukup.
		return fmt.Errorf("r2 %s: %w", method, err)
	}
	defer resp.Body.Close()
	// Baca terbatas untuk membuang body; isi error R2 tidak diteruskan
	// ke klien (bisa memuat detail akun), cukup statusnya di log server.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// S3 DELETE pada objek yang sudah tidak ada mengembalikan 204,
		// jadi status non-2xx di sini adalah kegagalan nyata.
		return fmt.Errorf("r2 %s gagal dengan status %d", method, resp.StatusCode)
	}
	return nil
}

// escapeKeyPath meng-escape tiap segmen key tanpa meng-escape "/".
func escapeKeyPath(key string) string {
	parts := strings.Split(key, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// signRequest menerapkan AWS Signature Version 4 (service s3, region auto).
func (s *r2Store) signRequest(req *http.Request, body []byte, now time.Time) {
	const region, service = "auto", "s3"
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")

	payloadHash := sha256Hex(body)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)

	signedHeaders, canonicalHeaders := canonicalizeHeaders(req)
	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI(req.URL),
		req.URL.RawQuery,
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStamp, region, service)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256Hex([]byte(canonicalRequest)),
	}, "\n")

	signingKey := deriveSigningKey(s.cfg.SecretAccessKey, dateStamp, region, service)
	signature := hex.EncodeToString(hmacSHA256(signingKey, []byte(stringToSign)))

	req.Header.Set("Authorization", fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		s.cfg.AccessKeyID, scope, signedHeaders, signature))
}

func canonicalizeHeaders(req *http.Request) (signedHeaders, canonicalHeaders string) {
	values := map[string]string{"host": req.URL.Host}
	for name, vals := range req.Header {
		values[strings.ToLower(name)] = strings.Join(vals, ",")
	}
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)

	var b strings.Builder
	for _, name := range names {
		b.WriteString(name)
		b.WriteByte(':')
		b.WriteString(strings.TrimSpace(values[name]))
		b.WriteByte('\n')
	}
	return strings.Join(names, ";"), b.String()
}

// canonicalURI: path yang sudah ter-escape; S3 tidak menormalisasi path.
func canonicalURI(u *url.URL) string {
	if u.EscapedPath() == "" {
		return "/"
	}
	return u.EscapedPath()
}

func deriveSigningKey(secret, dateStamp, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), []byte(dateStamp))
	kRegion := hmacSHA256(kDate, []byte(region))
	kService := hmacSHA256(kRegion, []byte(service))
	return hmacSHA256(kService, []byte("aws4_request"))
}

func hmacSHA256(key, data []byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write(data)
	return h.Sum(nil)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
