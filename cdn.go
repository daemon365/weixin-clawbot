package weixin

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const uploadMaxRetries = 3
const weixinMediaMaxBytes = 100 * 1024 * 1024

// DefaultCDNBaseURL is used when the server returns only a query parameter.
const DefaultCDNBaseURL = "https://novac2c.cdn.weixin.qq.com/c2c"

type UploadedFileInfo struct {
	FileKey                     string
	DownloadEncryptedQueryParam string
	AESKeyHex                   string
	FileSize                    int64
	FileSizeCiphertext          int64
}

type SaveMediaFunc func(buffer []byte, contentType, subdir string, maxBytes int64, originalFilename string) (string, error)
type SilkToWAVFunc func(silk []byte) ([]byte, error)

var extensionToMIME = map[string]string{
	".pdf":  "application/pdf",
	".doc":  "application/msword",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xls":  "application/vnd.ms-excel",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".ppt":  "application/vnd.ms-powerpoint",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".txt":  "text/plain",
	".csv":  "text/csv",
	".zip":  "application/zip",
	".tar":  "application/x-tar",
	".gz":   "application/gzip",
	".mp3":  "audio/mpeg",
	".ogg":  "audio/ogg",
	".wav":  "audio/wav",
	".mp4":  "video/mp4",
	".mov":  "video/quicktime",
	".webm": "video/webm",
	".mkv":  "video/x-matroska",
	".avi":  "video/x-msvideo",
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
	".bmp":  "image/bmp",
}

var mimeToExtension = map[string]string{
	"image/jpeg":        ".jpg",
	"image/jpg":         ".jpg",
	"image/png":         ".png",
	"image/gif":         ".gif",
	"image/webp":        ".webp",
	"image/bmp":         ".bmp",
	"video/mp4":         ".mp4",
	"video/quicktime":   ".mov",
	"video/webm":        ".webm",
	"video/x-matroska":  ".mkv",
	"video/x-msvideo":   ".avi",
	"audio/mpeg":        ".mp3",
	"audio/ogg":         ".ogg",
	"audio/wav":         ".wav",
	"application/pdf":   ".pdf",
	"application/zip":   ".zip",
	"application/x-tar": ".tar",
	"application/gzip":  ".gz",
	"text/plain":        ".txt",
	"text/csv":          ".csv",
}

func EncryptAESECB(plaintext, key []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	padded := pkcs7Pad(plaintext, block.BlockSize())
	out := make([]byte, len(padded))
	for bs := 0; bs < len(padded); bs += block.BlockSize() {
		block.Encrypt(out[bs:bs+block.BlockSize()], padded[bs:bs+block.BlockSize()])
	}
	return out, nil
}

func DecryptAESECB(ciphertext, key []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(ciphertext)%block.BlockSize() != 0 {
		return nil, fmt.Errorf("ciphertext size %d is not multiple of block size", len(ciphertext))
	}
	out := make([]byte, len(ciphertext))
	for bs := 0; bs < len(ciphertext); bs += block.BlockSize() {
		block.Decrypt(out[bs:bs+block.BlockSize()], ciphertext[bs:bs+block.BlockSize()])
	}
	return pkcs7Unpad(out, block.BlockSize())
}

func AESECBPaddedSize(plaintextSize int64) int64 {
	return ((plaintextSize / 16) + 1) * 16
}

func BuildCDNDownloadURL(encryptedQueryParam, cdnBaseURL string) string {
	cdnBaseURL = firstNonEmpty(cdnBaseURL, DefaultCDNBaseURL)
	return strings.TrimRight(cdnBaseURL, "/") + "/download?encrypted_query_param=" + url.QueryEscape(encryptedQueryParam)
}

func BuildCDNUploadURL(cdnBaseURL, uploadParam, fileKey string) string {
	cdnBaseURL = firstNonEmpty(cdnBaseURL, DefaultCDNBaseURL)
	return strings.TrimRight(cdnBaseURL, "/") + "/upload?encrypted_query_param=" + url.QueryEscape(uploadParam) + "&filekey=" + url.QueryEscape(fileKey)
}

// A full URL can come from an inbound message. Only follow it (and its
// redirects) to the configured CDN origin or a Weixin HTTPS CDN.
func fullCDNClient(client *http.Client, fullURL, cdnBaseURL string) (*http.Client, error) {
	base, _ := url.Parse(strings.TrimSpace(cdnBaseURL))
	allowed := func(u *url.URL) bool {
		if u == nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return false
		}
		if base != nil && u.Scheme == base.Scheme && strings.EqualFold(u.Host, base.Host) {
			return true
		}
		return u.Scheme == "https" && (u.Port() == "" || u.Port() == "443") &&
			strings.HasSuffix(strings.ToLower(u.Hostname()), ".cdn.weixin.qq.com")
	}
	if u, err := url.Parse(fullURL); err != nil || !allowed(u) {
		return nil, fmt.Errorf("invalid or untrusted CDN URL")
	}
	if client == nil {
		client = http.DefaultClient
	}
	guarded := *client
	guarded.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if !allowed(req.URL) {
			return fmt.Errorf("untrusted CDN redirect")
		}
		if client.CheckRedirect != nil {
			return client.CheckRedirect(req, via)
		}
		if len(via) >= 10 {
			return fmt.Errorf("too many CDN redirects")
		}
		return nil
	}
	return &guarded, nil
}

// Keep signed CDN query parameters out of application logs.
func cdnRequestError(err error) error {
	if e, ok := err.(*url.Error); ok {
		return &url.Error{Op: e.Op, URL: "[redacted]", Err: e.Err}
	}
	return err
}

func MIMEFromFilename(filename string) string {
	ext := strings.ToLower(filepath.Ext(filename))
	if mime, ok := extensionToMIME[ext]; ok {
		return mime
	}
	return "application/octet-stream"
}

func ExtensionFromMIME(mimeType string) string {
	ct := strings.TrimSpace(strings.ToLower(strings.SplitN(mimeType, ";", 2)[0]))
	if ext, ok := mimeToExtension[ct]; ok {
		return ext
	}
	return ".bin"
}

func ExtensionFromContentTypeOrURL(contentType, rawURL string) string {
	if contentType != "" {
		if ext := ExtensionFromMIME(contentType); ext != ".bin" {
			return ext
		}
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		return ".bin"
	}
	ext := strings.ToLower(filepath.Ext(u.Path))
	if _, ok := extensionToMIME[ext]; ok {
		return ext
	}
	return ".bin"
}

func UploadBufferToCDN(ctx context.Context, httpClient *http.Client, buf []byte, uploadParam, fileKey, cdnBaseURL string, aesKey []byte) (string, error) {
	return uploadBufferToURL(ctx, httpClient, buf, BuildCDNUploadURL(cdnBaseURL, uploadParam, fileKey), aesKey)
}

func uploadBufferToURL(ctx context.Context, httpClient *http.Client, buf []byte, uploadURL string, aesKey []byte) (string, error) {
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	ciphertext, err := EncryptAESECB(buf, aesKey)
	if err != nil {
		return "", err
	}

	var lastErr error
	for attempt := 1; attempt <= uploadMaxRetries; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, bytes.NewReader(ciphertext))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/octet-stream")

		resp, err := httpClient.Do(req)
		if err != nil {
			lastErr = cdnRequestError(err)
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()

		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			msg := firstNonEmpty(resp.Header.Get("x-error-message"), strings.TrimSpace(string(body)))
			return "", fmt.Errorf("CDN upload client error %d: %s", resp.StatusCode, msg)
		}
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("CDN upload server error %d: %s", resp.StatusCode, firstNonEmpty(resp.Header.Get("x-error-message"), strings.TrimSpace(string(body))))
			continue
		}
		downloadParam := strings.TrimSpace(resp.Header.Get("x-encrypted-param"))
		if downloadParam == "" {
			lastErr = fmt.Errorf("CDN upload missing x-encrypted-param header")
			continue
		}
		return downloadParam, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("CDN upload failed after %d attempts", uploadMaxRetries)
	}
	return "", lastErr
}

func DownloadAndDecryptBuffer(ctx context.Context, httpClient *http.Client, encryptedQueryParam, aesKeyBase64, cdnBaseURL string) ([]byte, error) {
	return downloadAndDecryptURL(ctx, httpClient, BuildCDNDownloadURL(encryptedQueryParam, cdnBaseURL), aesKeyBase64)
}

func downloadAndDecryptURL(ctx context.Context, httpClient *http.Client, rawURL, aesKeyBase64 string) ([]byte, error) {
	key, err := parseAESKey(aesKeyBase64)
	if err != nil {
		return nil, err
	}
	raw, err := downloadCDNBytes(ctx, httpClient, rawURL)
	if err != nil {
		return nil, err
	}
	return DecryptAESECB(raw, key)
}

func DownloadPlainCDNBuffer(ctx context.Context, httpClient *http.Client, encryptedQueryParam, cdnBaseURL string) ([]byte, error) {
	return downloadCDNBytes(ctx, httpClient, BuildCDNDownloadURL(encryptedQueryParam, cdnBaseURL))
}

func DownloadRemoteMediaToTemp(ctx context.Context, httpClient *http.Client, rawURL, destDir string) (string, error) {
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("remote media download failed: %d %s", resp.StatusCode, resp.Status)
	}
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", err
	}
	ext := ExtensionFromContentTypeOrURL(resp.Header.Get("Content-Type"), rawURL)
	filePath := filepath.Join(destDir, TempFileName("weixin-remote", ext))
	if err := os.WriteFile(filePath, data, 0o600); err != nil {
		return "", err
	}
	return filePath, nil
}

func TempFileName(prefix, ext string) string {
	return fmt.Sprintf("%s-%d-%s%s", prefix, time.Now().UnixMilli(), randomHex(4), ext)
}

func SaveMediaToDir(rootDir string) SaveMediaFunc {
	return func(buffer []byte, contentType, subdir string, maxBytes int64, originalFilename string) (string, error) {
		if maxBytes > 0 && int64(len(buffer)) > maxBytes {
			return "", fmt.Errorf("media too large: %d > %d", len(buffer), maxBytes)
		}
		dir := rootDir
		if subdir != "" {
			dir = filepath.Join(dir, subdir)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}

		name := originalFilename
		if name == "" {
			ext := ExtensionFromMIME(contentType)
			name = TempFileName("weixin-media", ext)
		}
		if !filepath.IsLocal(name) || strings.ContainsAny(name, "/\\") {
			return "", fmt.Errorf("invalid media filename")
		}
		// The original filename comes from the sender. Confine even symbolic
		// links to the selected media directory.
		root, err := os.OpenRoot(dir)
		if err != nil {
			return "", err
		}
		defer root.Close()
		f, err := root.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			return "", err
		}
		if _, err := f.Write(buffer); err != nil {
			f.Close()
			return "", err
		}
		if err := f.Close(); err != nil {
			return "", err
		}
		return filepath.Join(dir, name), nil
	}
}

func hasCDNLocation(media *CDNMedia) bool {
	return media != nil && (media.EncryptQueryParam != "" || strings.TrimSpace(media.FullURL) != "")
}

func downloadCDNMedia(ctx context.Context, client *http.Client, media *CDNMedia, aesKeyBase64, cdnBaseURL string) ([]byte, error) {
	rawURL := strings.TrimSpace(media.FullURL)
	if rawURL == "" {
		rawURL = BuildCDNDownloadURL(media.EncryptQueryParam, cdnBaseURL)
	} else {
		var err error
		client, err = fullCDNClient(client, rawURL, cdnBaseURL)
		if err != nil {
			return nil, err
		}
	}
	if aesKeyBase64 == "" {
		return downloadCDNBytes(ctx, client, rawURL)
	}
	return downloadAndDecryptURL(ctx, client, rawURL, aesKeyBase64)
}

func DownloadMediaFromItem(ctx context.Context, item MessageItem, cdnBaseURL string, httpClient *http.Client, saveMedia SaveMediaFunc, silkToWAV SilkToWAVFunc) (*InboundMediaOptions, error) {
	result := &InboundMediaOptions{}
	switch item.Type {
	case MessageItemTypeImage:
		if item.ImageItem == nil || !hasCDNLocation(item.ImageItem.Media) {
			return result, nil
		}
		aesKeyBase64 := item.ImageItem.Media.AESKey
		if item.ImageItem.AESKeyHex != "" {
			aesKeyBase64 = base64.StdEncoding.EncodeToString([]byte(item.ImageItem.AESKeyHex))
		}
		data, err := downloadCDNMedia(ctx, httpClient, item.ImageItem.Media, aesKeyBase64, cdnBaseURL)
		if err != nil {
			return result, err
		}
		path, err := saveMedia(data, "", "inbound", weixinMediaMaxBytes, "")
		if err != nil {
			return result, err
		}
		result.DecryptedPicPath = path
	case MessageItemTypeVoice:
		if item.VoiceItem == nil || !hasCDNLocation(item.VoiceItem.Media) || item.VoiceItem.Media.AESKey == "" {
			return result, nil
		}
		silkBuf, err := downloadCDNMedia(ctx, httpClient, item.VoiceItem.Media, item.VoiceItem.Media.AESKey, cdnBaseURL)
		if err != nil {
			return result, err
		}
		if silkToWAV != nil {
			if wavBuf, err := silkToWAV(silkBuf); err == nil && len(wavBuf) > 0 {
				path, err := saveMedia(wavBuf, "audio/wav", "inbound", weixinMediaMaxBytes, "")
				if err != nil {
					return result, err
				}
				result.DecryptedVoicePath = path
				result.VoiceMediaType = "audio/wav"
				return result, nil
			}
		}
		path, err := saveMedia(silkBuf, "audio/silk", "inbound", weixinMediaMaxBytes, "")
		if err != nil {
			return result, err
		}
		result.DecryptedVoicePath = path
		result.VoiceMediaType = "audio/silk"
	case MessageItemTypeFile:
		if item.FileItem == nil || !hasCDNLocation(item.FileItem.Media) || item.FileItem.Media.AESKey == "" {
			return result, nil
		}
		data, err := downloadCDNMedia(ctx, httpClient, item.FileItem.Media, item.FileItem.Media.AESKey, cdnBaseURL)
		if err != nil {
			return result, err
		}
		mime := MIMEFromFilename(firstNonEmpty(item.FileItem.FileName, "file.bin"))
		path, err := saveMedia(data, mime, "inbound", weixinMediaMaxBytes, item.FileItem.FileName)
		if err != nil {
			return result, err
		}
		result.DecryptedFilePath = path
		result.FileMediaType = mime
	case MessageItemTypeVideo:
		if item.VideoItem == nil || !hasCDNLocation(item.VideoItem.Media) || item.VideoItem.Media.AESKey == "" {
			return result, nil
		}
		data, err := downloadCDNMedia(ctx, httpClient, item.VideoItem.Media, item.VideoItem.Media.AESKey, cdnBaseURL)
		if err != nil {
			return result, err
		}
		path, err := saveMedia(data, "video/mp4", "inbound", weixinMediaMaxBytes, "")
		if err != nil {
			return result, err
		}
		result.DecryptedVideoPath = path
	}
	return result, nil
}

func UploadFileToWeixin(ctx context.Context, filePath, toUserID, cdnBaseURL string, apiOpts APIOptions) (*UploadedFileInfo, error) {
	return uploadMediaToCDN(ctx, filePath, toUserID, cdnBaseURL, UploadMediaTypeImage, apiOpts)
}

func UploadVideoToWeixin(ctx context.Context, filePath, toUserID, cdnBaseURL string, apiOpts APIOptions) (*UploadedFileInfo, error) {
	return uploadMediaToCDN(ctx, filePath, toUserID, cdnBaseURL, UploadMediaTypeVideo, apiOpts)
}

func UploadFileAttachmentToWeixin(ctx context.Context, filePath, toUserID, cdnBaseURL string, apiOpts APIOptions) (*UploadedFileInfo, error) {
	return uploadMediaToCDN(ctx, filePath, toUserID, cdnBaseURL, UploadMediaTypeFile, apiOpts)
}

func uploadMediaToCDN(ctx context.Context, filePath, toUserID, cdnBaseURL string, mediaType int, apiOpts APIOptions) (*UploadedFileInfo, error) {
	api := NewAPIClient(apiOpts)
	return uploadMediaToCDNWithAPI(ctx, filePath, toUserID, cdnBaseURL, mediaType, api, apiOpts.HTTPClient, 0)
}

func uploadMediaToCDNWithAPI(ctx context.Context, filePath, toUserID, cdnBaseURL string, mediaType int, api MessageAPI, httpClient *http.Client, timeout time.Duration) (*UploadedFileInfo, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}

	md5sum := md5.Sum(data)
	fileSize := int64(len(data))
	fileSizeCiphertext := AESECBPaddedSize(fileSize)
	fileKey := randomHex(16)
	aesKey := make([]byte, 16)
	if _, err := rand.Read(aesKey); err != nil {
		return nil, err
	}

	uploadURLResp, err := api.GetUploadURL(ctx, GetUploadURLRequest{
		FileKey:     fileKey,
		MediaType:   mediaType,
		ToUserID:    toUserID,
		RawSize:     fileSize,
		RawFileMD5:  hex.EncodeToString(md5sum[:]),
		FileSize:    fileSizeCiphertext,
		NoNeedThumb: true,
		AESKey:      hex.EncodeToString(aesKey),
	}, timeout)
	if err != nil {
		return nil, err
	}
	uploadURL := strings.TrimSpace(uploadURLResp.UploadFullURL)
	if uploadURL == "" && uploadURLResp.UploadParam == "" {
		return nil, fmt.Errorf("getUploadURL returned no upload_param or upload_full_url")
	}

	if httpClient == nil {
		if apiClient, ok := api.(*APIClient); ok && apiClient.httpClient != nil {
			httpClient = apiClient.httpClient
		} else {
			httpClient = &http.Client{}
		}
	}

	if uploadURL == "" {
		uploadURL = BuildCDNUploadURL(cdnBaseURL, uploadURLResp.UploadParam, fileKey)
	} else {
		httpClient, err = fullCDNClient(httpClient, uploadURL, cdnBaseURL)
		if err != nil {
			return nil, err
		}
	}
	downloadParam, err := uploadBufferToURL(ctx, httpClient, data, uploadURL, aesKey)
	if err != nil {
		return nil, err
	}

	return &UploadedFileInfo{
		FileKey:                     fileKey,
		DownloadEncryptedQueryParam: downloadParam,
		AESKeyHex:                   hex.EncodeToString(aesKey),
		FileSize:                    fileSize,
		FileSizeCiphertext:          fileSizeCiphertext,
	}, nil
}

func downloadCDNBytes(ctx context.Context, httpClient *http.Client, rawURL string) ([]byte, error) {
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, cdnRequestError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("CDN download %d %s: %s", resp.StatusCode, resp.Status, strings.TrimSpace(string(body)))
	}
	return io.ReadAll(resp.Body)
}

func parseAESKey(aesKeyBase64 string) ([]byte, error) {
	decoded, err := base64.StdEncoding.DecodeString(aesKeyBase64)
	if err != nil {
		return nil, err
	}
	if len(decoded) == 16 {
		return decoded, nil
	}
	if len(decoded) == 32 && isHexASCII(decoded) {
		return hex.DecodeString(string(decoded))
	}
	return nil, fmt.Errorf("aes_key must decode to 16 raw bytes or 32-char hex string, got %d bytes", len(decoded))
}

func isHexASCII(buf []byte) bool {
	for _, b := range buf {
		switch {
		case b >= '0' && b <= '9':
		case b >= 'a' && b <= 'f':
		case b >= 'A' && b <= 'F':
		default:
			return false
		}
	}
	return true
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	padLen := blockSize - (len(data) % blockSize)
	if padLen == 0 {
		padLen = blockSize
	}
	return append(data, bytes.Repeat([]byte{byte(padLen)}, padLen)...)
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, fmt.Errorf("invalid PKCS7 data length")
	}
	padLen := int(data[len(data)-1])
	if padLen == 0 || padLen > blockSize || padLen > len(data) {
		return nil, fmt.Errorf("invalid PKCS7 padding")
	}
	for _, b := range data[len(data)-padLen:] {
		if int(b) != padLen {
			return nil, fmt.Errorf("invalid PKCS7 padding")
		}
	}
	return data[:len(data)-padLen], nil
}
