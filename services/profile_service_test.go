package services

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"money-tracker-ai/models"
)

// --- fakes ---

type fakeUserRepo struct {
	user *models.User
}

func (f *fakeUserRepo) FindByID(id uint) (*models.User, error) {
	if f.user == nil || f.user.ID != id {
		return nil, errors.New("not found")
	}
	cp := *f.user
	return &cp, nil
}
func (f *fakeUserRepo) FindByEmail(string) (*models.User, error)    { return nil, errors.New("unused") }
func (f *fakeUserRepo) FindByGoogleID(string) (*models.User, error) { return nil, errors.New("unused") }
func (f *fakeUserRepo) Create(*models.User) error                   { return errors.New("unused") }
func (f *fakeUserRepo) Update(*models.User) error                   { return errors.New("unused") }
func (f *fakeUserRepo) UpdateFields(id uint, fields map[string]interface{}) error {
	if f.user == nil || f.user.ID != id {
		return errors.New("not found")
	}
	if v, ok := fields["name"]; ok {
		f.user.Name = v.(string)
	}
	if v, ok := fields["avatar_url"]; ok {
		f.user.AvatarURL = v.(string)
	}
	return nil
}

type fakeStore struct {
	putURL     string
	putErr     error
	deleted    []string
	deleteErr  error
	putCalls   int
	lastJPEG   []byte
	lastUserID uint
}

func (f *fakeStore) PutAvatar(_ context.Context, userID uint, data []byte) (string, error) {
	f.putCalls++
	f.lastUserID = userID
	f.lastJPEG = data
	if f.putErr != nil {
		return "", f.putErr
	}
	return f.putURL, nil
}
func (f *fakeStore) DeleteByPublicURL(_ context.Context, u string) error {
	f.deleted = append(f.deleted, u)
	return f.deleteErr
}

func makeJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{200, 30, 30, 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{30, 30, 200, 128})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Fixture WebP 64x48 dibuat dengan Pillow (lossy, lossless, lossy+alpha).
const (
	webpLossyB64    = "UklGRk4AAABXRUJQVlA4IEIAAACQAwCdASpAADAAPm02mEkkIyKhIqgAgA2JZwB2AAAqszoTaYoAAP7wOEP/4ta3C0sP//tLP/qWf/Us/xiVFKscAAA="
	webpLosslessB64 = "UklGRiQAAABXRUJQVlA4TBcAAAAvP8ALAAdQjyLXo/8BICH8Xy9G9D/1AwA="
	webpAlphaB64    = "UklGRnIAAABXRUJQVlA4WAoAAAAQAAAAPwAALwAAQUxQSAoAAAABB1DAiAhERP8DVlA4IEIAAACQAwCdASpAADAAPm02mEkkIyKhIqgAgA2JZwB2AAAqszoTaYoAAP7wOEP/4ta3C0sP//tLP/qWf/Us/xiVFKscAAA="
)

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func decodeJPEGSize(t *testing.T, data []byte) (int, int) {
	t.Helper()
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("hasil bukan JPEG valid: %v", err)
	}
	return cfg.Width, cfg.Height
}

// --- validasi nama ---

func TestValidateProfileName(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"  Fura  ", "Fura", false},
		{"", "", true},
		{"   ", "", true},
		{strings.Repeat("a", 100), strings.Repeat("a", 100), false},
		{strings.Repeat("a", 101), "", true},
		// 100 rune multibyte (200 byte) harus lolos: hitungan rune.
		{strings.Repeat("é", 100), strings.Repeat("é", 100), false},
		{strings.Repeat("é", 101), "", true},
	}
	for _, tc := range cases {
		got, err := ValidateProfileName(tc.in)
		if tc.wantErr && err == nil {
			t.Errorf("ValidateProfileName(%q): mau error, dapat %q", tc.in, got)
		}
		if !tc.wantErr && (err != nil || got != tc.want) {
			t.Errorf("ValidateProfileName(%q) = %q, %v; mau %q", tc.in, got, err, tc.want)
		}
	}
}

// --- proses gambar ---

func TestProcessAvatarFormatsAndCropResize(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want int // sisi hasil persegi
	}{
		{"jpeg landscape besar", makeJPEG(t, 1200, 800), 512},
		{"jpeg kecil tidak di-upscale", makeJPEG(t, 100, 50), 50},
		{"png alpha", makePNG(t, 300, 300), 300},
		{"webp lossy", mustB64(t, webpLossyB64), 48},
		{"webp lossless", mustB64(t, webpLosslessB64), 48},
		{"webp alpha", mustB64(t, webpAlphaB64), 48},
	}
	for _, tc := range cases {
		out, err := ProcessAvatar(tc.data)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		w, h := decodeJPEGSize(t, out)
		if w != tc.want || h != tc.want {
			t.Errorf("%s: hasil %dx%d, mau %dx%d", tc.name, w, h, tc.want, tc.want)
		}
	}
}

func TestProcessAvatarRejects(t *testing.T) {
	if _, err := ProcessAvatar([]byte("ini bukan gambar sama sekali")); !errors.Is(err, ErrAvatarInvalidType) {
		t.Errorf("non-gambar: err=%v", err)
	}
	// GIF asli tetap ditolak (di luar daftar).
	if _, err := ProcessAvatar([]byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")); !errors.Is(err, ErrAvatarInvalidType) {
		t.Errorf("gif: err=%v", err)
	}
	// Magic JPEG tapi isi rusak.
	if _, err := ProcessAvatar([]byte{0xFF, 0xD8, 0xFF, 0x00, 0x01, 0x02}); !errors.Is(err, ErrAvatarInvalidType) {
		t.Errorf("jpeg rusak: err=%v", err)
	}
	// Lebih dari 2 MiB.
	big := make([]byte, MaxAvatarBytes+1)
	copy(big, makeJPEG(t, 10, 10))
	if _, err := ProcessAvatar(big); !errors.Is(err, ErrAvatarTooLarge) {
		t.Errorf("terlalu besar: err=%v", err)
	}
	// Decompression bomb: header PNG mengklaim 8000x8000 (64MP).
	if _, err := ProcessAvatar(pngHeaderOnly(8000, 8000)); !errors.Is(err, ErrAvatarTooManyPx) {
		t.Errorf("bomb piksel: err=%v", err)
	}
	if _, err := ProcessAvatar(pngHeaderOnly(9000, 10)); !errors.Is(err, ErrAvatarTooManyPx) {
		t.Errorf("bomb sisi: err=%v", err)
	}
}

// pngHeaderOnly membuat PNG hanya berisi signature + IHDR valid.
func pngHeaderOnly(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'})
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // color type RGB
	chunk := append([]byte("IHDR"), ihdr...)
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(ihdr)))
	buf.Write(chunk)
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	return buf.Bytes()
}

// --- service ---

func TestProfileServiceUploadAndDelete(t *testing.T) {
	repo := &fakeUserRepo{user: &models.User{ID: 7, Name: "Fura", Email: "f@example.com", AvatarURL: "https://cdn.example.com/avatars/7/lama.jpg"}}
	store := &fakeStore{putURL: "https://cdn.example.com/avatars/7/baru.jpg"}
	svc := NewProfileService(repo, store)

	prof, err := svc.UploadAvatar(context.Background(), 7, makeJPEG(t, 800, 600))
	if err != nil {
		t.Fatal(err)
	}
	if prof.AvatarURL != store.putURL || repo.user.AvatarURL != store.putURL {
		t.Errorf("avatar_url tidak tersimpan: %+v", prof)
	}
	if len(store.deleted) != 1 || store.deleted[0] != "https://cdn.example.com/avatars/7/lama.jpg" {
		t.Errorf("objek lama tidak dihapus: %v", store.deleted)
	}
	if w, h := decodeJPEGSize(t, store.lastJPEG); w != 512 || h != 512 {
		t.Errorf("yang diunggah %dx%d, mau 512x512", w, h)
	}

	prof, err = svc.DeleteAvatar(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if prof.AvatarURL != "" || repo.user.AvatarURL != "" {
		t.Errorf("avatar_url harus kosong: %+v", prof)
	}
}

func TestProfileServiceStorageNotConfigured(t *testing.T) {
	repo := &fakeUserRepo{user: &models.User{ID: 7, Name: "Fura", AvatarURL: "https://cdn.example.com/avatars/7/lama.jpg"}}
	store := &fakeStore{putErr: ErrStorageNotConfigured}
	svc := NewProfileService(repo, store)

	if _, err := svc.UploadAvatar(context.Background(), 7, makeJPEG(t, 100, 100)); !errors.Is(err, ErrStorageNotConfigured) {
		t.Fatalf("err=%v, mau ErrStorageNotConfigured", err)
	}
	if repo.user.AvatarURL != "https://cdn.example.com/avatars/7/lama.jpg" {
		t.Error("profil berubah padahal upload gagal")
	}

	// Delete saat sudah kosong tetap sukses walau storage error.
	repo.user.AvatarURL = ""
	store.deleteErr = ErrStorageNotConfigured
	prof, err := svc.DeleteAvatar(context.Background(), 7)
	if err != nil || prof.AvatarURL != "" {
		t.Errorf("delete kosong: prof=%+v err=%v", prof, err)
	}
}

// --- R2 / SigV4 ---

func testR2Config() R2Config {
	return R2Config{
		AccountID:       "acct123",
		AccessKeyID:     "AKIDEXAMPLE",
		SecretAccessKey: "secret-example",
		Bucket:          "avatars-bucket",
		PublicBaseURL:   "https://cdn.example.com/",
	}
}

func TestR2NotConfigured(t *testing.T) {
	store := NewR2Store(R2Config{})
	if _, err := store.PutAvatar(context.Background(), 1, []byte("x")); !errors.Is(err, ErrStorageNotConfigured) {
		t.Errorf("put: err=%v", err)
	}
	if err := store.DeleteByPublicURL(context.Background(), ""); err != nil {
		t.Errorf("delete kosong harus sukses: %v", err)
	}
	if err := store.DeleteByPublicURL(context.Background(), "https://x/y.jpg"); !errors.Is(err, ErrStorageNotConfigured) {
		t.Errorf("delete tak terkonfigurasi: err=%v", err)
	}
	// Sebagian env terisi tetap belum terkonfigurasi.
	partial := testR2Config()
	partial.SecretAccessKey = ""
	if partial.Configured() {
		t.Error("config parsial dianggap terkonfigurasi")
	}
}

func TestR2PutAndDeleteAgainstFakeServer(t *testing.T) {
	var gotMethod, gotPath, gotAuth, gotCT, gotCC, gotSHA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotCT = r.Header.Get("Content-Type")
		gotCC = r.Header.Get("Cache-Control")
		gotSHA = r.Header.Get("X-Amz-Content-Sha256")
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store := &r2Store{cfg: testR2Config(), client: srv.Client(), now: time.Now, endpoint: srv.URL}
	url, err := store.PutAvatar(context.Background(), 42, []byte("jpegbytes"))
	if err != nil {
		t.Fatal(err)
	}
	// Base URL berakhiran "/" tidak boleh menghasilkan double slash.
	if !regexp.MustCompile(`^https://cdn\.example\.com/avatars/42/[0-9a-f]{32}\.jpg$`).MatchString(url) {
		t.Errorf("URL publik tidak sesuai pola: %s", url)
	}
	if gotMethod != http.MethodPut || !strings.HasPrefix(gotPath, "/avatars-bucket/avatars/42/") {
		t.Errorf("request: %s %s", gotMethod, gotPath)
	}
	if gotCT != "image/jpeg" || !strings.Contains(gotCC, "immutable") {
		t.Errorf("header: CT=%q CC=%q", gotCT, gotCC)
	}
	if gotSHA != sha256Hex([]byte("jpegbytes")) {
		t.Errorf("payload hash salah: %s", gotSHA)
	}
	if !strings.HasPrefix(gotAuth, "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/") ||
		!strings.Contains(gotAuth, "/auto/s3/aws4_request") ||
		!strings.Contains(gotAuth, "SignedHeaders=") ||
		strings.Contains(gotAuth, "secret-example") {
		t.Errorf("Authorization tidak sesuai: %s", gotAuth)
	}

	// Hapus URL milik kita -> DELETE ke key yang sama.
	if err := store.DeleteByPublicURL(context.Background(), url); err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodDelete {
		t.Errorf("delete: method=%s", gotMethod)
	}

	// URL asing / di luar prefix tidak boleh memicu request apa pun.
	gotMethod = ""
	for _, foreign := range []string{
		"https://evil.example.com/avatars/42/x.jpg",
		"https://cdn.example.com/lainnya/x.jpg",
		"https://cdn.example.com/avatars/../rahasia.jpg",
	} {
		if err := store.DeleteByPublicURL(context.Background(), foreign); err != nil {
			t.Errorf("delete asing %s: %v", foreign, err)
		}
	}
	if gotMethod != "" {
		t.Errorf("URL asing memicu request %s", gotMethod)
	}
}

func TestSigV4Deterministic(t *testing.T) {
	store := &r2Store{cfg: testR2Config()}
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	sign := func(body []byte) string {
		req, _ := http.NewRequest(http.MethodPut,
			"https://acct123.r2.cloudflarestorage.com/avatars-bucket/avatars/1/abc.jpg",
			bytes.NewReader(body))
		req.Header.Set("Content-Type", "image/jpeg")
		store.signRequest(req, body, now)
		return req.Header.Get("Authorization")
	}
	a, b := sign([]byte("isi")), sign([]byte("isi"))
	if a != b {
		t.Errorf("signing tidak deterministik:\n%s\n%s", a, b)
	}
	if sign([]byte("isi lain")) == a {
		t.Error("signature harus berubah bila body berubah")
	}
	// Credential scope persis format SigV4 R2.
	if !strings.Contains(a, "Credential=AKIDEXAMPLE/20261224/auto/s3/aws4_request") {
		t.Errorf("scope salah: %s", a)
	}
	if !regexp.MustCompile(`Signature=[0-9a-f]{64}$`).MatchString(a) {
		t.Errorf("signature bukan hex sha256: %s", a)
	}
}
