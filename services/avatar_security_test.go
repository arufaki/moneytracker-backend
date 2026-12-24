package services

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const xssPayload = `<script>alert("xss")</script>`

// Malicious uploads must be rejected outright or neutralized by the
// decode + JPEG re-encode: the stored object is always a clean JPEG
// produced by our encoder, never attacker bytes.
func TestProcessAvatarMaliciousPayloads(t *testing.T) {
	rejected := map[string][]byte{
		"svg berisi script":     []byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><script>alert(2)</script></svg>`),
		"html diganti nama jpg": []byte(`<!DOCTYPE html><html><body>` + xssPayload + `</body></html>`),
		"polyglot html+jpeg":    append([]byte("<html>"+xssPayload), makeJPEG(t, 10, 10)...),
		"gif polyglot":          append([]byte("GIF89a"), []byte(xssPayload)...),
		"kosong":                {},
	}
	for name, data := range rejected {
		if _, err := ProcessAvatar(data); !errors.Is(err, ErrAvatarInvalidType) {
			t.Errorf("%s: err=%v, mau ErrAvatarInvalidType", name, err)
		}
	}

	neutralized := map[string][]byte{
		// Valid JPEG with HTML/script appended after EOI.
		"jpeg + payload menempel": append(makeJPEG(t, 64, 64), []byte(xssPayload)...),
		// Valid JPEG with a script-bearing EXIF APP1 segment.
		"jpeg + exif script": jpegWithAPP1(t, []byte("Exif\x00\x00"+xssPayload)),
		// Valid PNG with a tEXt chunk carrying script.
		"png + text chunk script": pngWithTextChunk(t, makePNG(t, 64, 64), xssPayload),
		// Valid WebP with script appended.
		"webp + payload menempel": append(mustB64(t, webpLossyB64), []byte(xssPayload)...),
	}
	for name, data := range neutralized {
		out, err := ProcessAvatar(data)
		if err != nil {
			t.Errorf("%s: ditolak (%v), mau dinetralisasi", name, err)
			continue
		}
		if bytes.Contains(out, []byte(xssPayload)) || bytes.Contains(out, []byte("<script")) {
			t.Errorf("%s: payload script masih ada di hasil re-encode", name)
		}
		// Output is exactly one JPEG: SOI ... EOI, nothing after.
		if len(out) < 4 || out[0] != 0xFF || out[1] != 0xD8 ||
			out[len(out)-2] != 0xFF || out[len(out)-1] != 0xD9 {
			t.Errorf("%s: hasil bukan JPEG bersih (awal/akhir % x)", name, out[:min(4, len(out))])
		}
		decodeJPEGSize(t, out) // hasil harus JPEG yang bisa di-decode
	}
}

// jpegWithAPP1 inserts an APP1 segment right after the SOI marker.
func jpegWithAPP1(t *testing.T, payload []byte) []byte {
	t.Helper()
	jpegData := makeJPEG(t, 32, 32)
	var buf bytes.Buffer
	buf.Write(jpegData[:2]) // SOI
	buf.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&buf, binary.BigEndian, uint16(len(payload)+2))
	buf.Write(payload)
	buf.Write(jpegData[2:])
	return buf.Bytes()
}

// pngWithTextChunk inserts a tEXt chunk before IEND.
func pngWithTextChunk(t *testing.T, pngData []byte, text string) []byte {
	t.Helper()
	iend := bytes.LastIndex(pngData, []byte("IEND"))
	if iend < 4 {
		t.Fatal("fixture PNG tidak punya IEND")
	}
	data := append([]byte("Comment\x00"), text...)
	chunk := append([]byte("tEXt"), data...)
	var buf bytes.Buffer
	buf.Write(pngData[:iend-4]) // up to IEND length field
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(data)))
	buf.Write(chunk)
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	buf.Write(pngData[iend-4:])
	return buf.Bytes()
}

// The stored object always carries fixed safe metadata and a random
// key, whatever the client claimed the file was.
func TestR2PutFixedMetadataAndRandomKey(t *testing.T) {
	var gotCT, gotCD, gotCC string
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCT = r.Header.Get("Content-Type")
		gotCD = r.Header.Get("Content-Disposition")
		gotCC = r.Header.Get("Cache-Control")
		paths = append(paths, r.URL.Path)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store := &r2Store{cfg: testR2Config(), client: srv.Client(), now: time.Now, endpoint: srv.URL}
	url1, err := store.PutAvatar(context.Background(), 42, []byte("jpeg"))
	if err != nil {
		t.Fatal(err)
	}
	url2, err := store.PutAvatar(context.Background(), 42, []byte("jpeg"))
	if err != nil {
		t.Fatal(err)
	}
	if gotCT != "image/jpeg" {
		t.Errorf("Content-Type objek=%q, mau image/jpeg", gotCT)
	}
	if gotCD != "inline" {
		t.Errorf("Content-Disposition objek=%q, mau inline", gotCD)
	}
	if !strings.Contains(gotCC, "immutable") {
		t.Errorf("Cache-Control objek=%q", gotCC)
	}
	if url1 == url2 || paths[0] == paths[1] {
		t.Errorf("key objek tidak acak: %s vs %s", url1, url2)
	}
	// Key carries no client-controlled filename or extension tricks.
	if !strings.HasSuffix(url1, ".jpg") || strings.Contains(url1, "..") {
		t.Errorf("URL objek mencurigakan: %s", url1)
	}
}

func TestR2PublicBaseURLMustBeHTTPS(t *testing.T) {
	cfg := testR2Config()
	cfg.PublicBaseURL = "http://cdn.example.com"
	if cfg.Configured() {
		t.Error("public base http (bukan localhost) harus ditolak: mixed content / MITM")
	}
	cfg.PublicBaseURL = "http://localhost:9000"
	if !cfg.Configured() {
		t.Error("http localhost untuk dev lokal harus boleh")
	}
	cfg.PublicBaseURL = "https://user:pass@cdn.example.com"
	if cfg.Configured() {
		t.Error("public base dengan userinfo harus ditolak")
	}
	cfg.PublicBaseURL = "javascript:alert(1)"
	if cfg.Configured() {
		t.Error("skema non-http(s) harus ditolak")
	}
}
