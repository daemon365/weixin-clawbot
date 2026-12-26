package weixin

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCDNURLDefaults(t *testing.T) {
	t.Parallel()
	if got := BuildCDNDownloadURL("a+b", ""); got != "https://novac2c.cdn.weixin.qq.com/c2c/download?encrypted_query_param=a%2Bb" {
		t.Errorf("download URL: %s", got)
	}
	if got := BuildCDNUploadURL("", "a+b", "k"); got != "https://novac2c.cdn.weixin.qq.com/c2c/upload?encrypted_query_param=a%2Bb&filekey=k" {
		t.Errorf("upload URL: %s", got)
	}
}

func TestUploadMediaPrefersFullURL(t *testing.T) {
	t.Parallel()
	const target = "/signed/upload?sig=a%2Fb%2B&b=2"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.RequestURI {
		case "/ilink/bot/getuploadurl":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"upload_full_url": " http://" + r.Host + target + " ",
				"upload_param":    "ignored",
			})
		case target:
			if r.Method != http.MethodPost || r.ContentLength != AESECBPaddedSize(4) || r.Header.Get("Authorization") != "" {
				t.Errorf("unexpected upload method, length or authorization")
			}
			w.Header().Set("x-encrypted-param", "download-param")
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	path := filepath.Join(t.TempDir(), "test.txt")
	if err := os.WriteFile(path, []byte("test"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := UploadFileAttachmentToWeixin(t.Context(), path, "user", server.URL+"/c2c", APIOptions{
		BaseURL: server.URL, HTTPClient: server.Client(), Token: "api-only",
	})
	if err != nil || got.DownloadEncryptedQueryParam != "download-param" {
		t.Fatalf("upload via full URL: %#v, %v", got, err)
	}
	api := &uploadStubAPI{resp: GetUploadURLResponse{UploadFullURL: server.URL + target}}
	if _, err := uploadMediaToCDNWithAPI(t.Context(), path, "user", server.URL, UploadMediaTypeFile, api, nil, 0); err != nil {
		t.Fatalf("upload with full URL only: %v", err)
	}
}

func TestDownloadMediaFullURL(t *testing.T) {
	t.Parallel()
	key := []byte("1234567890abcdef")
	const plain = "test media"
	encrypted, err := EncryptAESECB([]byte(plain), key)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.RequestURI {
		case "/signed?sig=a%2Fb%2B":
			_, _ = w.Write(encrypted)
		case "/plain", "/download?encrypted_query_param=fallback":
			_, _ = w.Write([]byte(plain))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	var media CDNMedia
	if err := json.Unmarshal([]byte(`{"full_url":"`+server.URL+`/signed?sig=a%2Fb%2B","aes_key":"`+base64.StdEncoding.EncodeToString(key)+`"}`), &media); err != nil {
		t.Fatal(err)
	}
	items := map[string]MessageItem{
		"image":    {Type: MessageItemTypeImage, ImageItem: &ImageItem{Media: &media}},
		"file":     {Type: MessageItemTypeFile, FileItem: &FileItem{Media: &media, FileName: "test.txt"}},
		"video":    {Type: MessageItemTypeVideo, VideoItem: &VideoItem{Media: &media}},
		"voice":    {Type: MessageItemTypeVoice, VoiceItem: &VoiceItem{Media: &media}},
		"plain":    {Type: MessageItemTypeImage, ImageItem: &ImageItem{Media: &CDNMedia{FullURL: server.URL + "/plain", EncryptQueryParam: "ignored"}}},
		"fallback": {Type: MessageItemTypeImage, ImageItem: &ImageItem{Media: &CDNMedia{FullURL: " ", EncryptQueryParam: "fallback"}}},
	}
	for name, item := range items {
		t.Run(name, func(t *testing.T) {
			got, err := DownloadMediaFromItem(t.Context(), item, server.URL, server.Client(), SaveMediaToDir(t.TempDir()), nil)
			if err != nil {
				t.Fatal(err)
			}
			path := firstNonEmpty(got.DecryptedPicPath, got.DecryptedFilePath, got.DecryptedVoicePath, got.DecryptedVideoPath)
			if data, err := os.ReadFile(path); err != nil || string(data) != plain {
				t.Fatalf("saved media: %q, %v", data, err)
			}
		})
	}
}

func TestFullCDNURLTrust(t *testing.T) {
	t.Parallel()
	for _, u := range []string{
		"http://novac2c.cdn.weixin.qq.com/path",
		"https://cdn.weixin.qq.com.example.org/path",
		"https://user:password@novac2c.cdn.weixin.qq.com/path",
		"http://127.0.0.1:5000/path",
		"file:///etc/hosts",
	} {
		if _, err := fullCDNClient(nil, u, ""); err == nil {
			t.Errorf("accepted %q", u)
		}
	}
	if _, err := fullCDNClient(nil, DefaultCDNBaseURL+"/download", ""); err != nil {
		t.Fatal(err)
	}
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("followed redirect away from the configured CDN")
	}))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"?sig=secret", http.StatusFound)
	}))
	defer server.Close()
	media := &CDNMedia{FullURL: server.URL + "/signed?sig=secret"}
	item := MessageItem{Type: MessageItemTypeImage, ImageItem: &ImageItem{Media: media}}
	_, err := DownloadMediaFromItem(t.Context(), item, server.URL, server.Client(), SaveMediaToDir(t.TempDir()), nil)
	if err == nil || !strings.Contains(err.Error(), "untrusted CDN redirect") || strings.Contains(err.Error(), "secret") {
		t.Fatalf("redirect error: %v", err)
	}
}

func TestSaveMediaToDirRejectsEscapingFilename(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	save := SaveMediaToDir(dir)
	for _, name := range []string{"../escape.txt", `..\escape.txt`, "/escape.txt"} {
		if _, err := save([]byte("test"), "", "inbound", 32, name); err == nil {
			t.Errorf("accepted filename %q", name)
		}
	}
	if err := os.Symlink("../escape.txt", filepath.Join(dir, "inbound", "link.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := save([]byte("test"), "", "inbound", 32, "link.txt"); err == nil {
		t.Error("followed symlink outside inbound directory")
	}
}
