package external

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// spotisaver.net: sumber audio Spotify yang berkasnya SUDAH ber-ID3 lengkap
// (TIT2/TPE1 semua artis/TALB/TCON/TYER/TXXX RELEASEDATE/APIC 640x640).
// Karena itu ia jadi engine pertama di FetchSpotify — tag tidak perlu ditulis
// bot, dan cover di file sama dengan cover di chat.
//
// Protokolnya berantai (tanpa captcha, `requiresVerification: false`):
//
//	GET  /                                  → cookie sesi + config `wire`
//	GET  /api/get_request_token.php         → request_token
//	GET  /api/get_signature.php             → token+exp untuk aksi tertentu
//	GET  /api/get_playlist.php?url=..&lang= → metadata track
//	GET  /api/get_signature.php (download)  → token+exp unduh
//	POST /api/download_track.php            → {download_url, filename}
//
// Nama parameter query dan nama header signature DIROTASI server dan hanya
// tertulis di halaman utama (`playlistRequestSignature.wire`), jadi keduanya
// wajib di-parse setiap sesi — jangan pernah di-hardcode. Server juga mengikat
// token ke cookie sesi, maka satu rangkaian request harus memakai cookie jar
// yang sama.
//
// Link unduhan menunjuk CDN `sN-dl.musicsaver.net` dengan masa berlaku ±16
// menit (field `relay.exp`), jadi hasil ini AMAN di-cache 5 menit tapi TIDAK
// boleh disimpan lebih lama.

const (
	spotisaverBase = "https://spotisaver.net"
	spotisaverLang = "en"

	// spotisaverTimeout membatasi SATU rangkaian request (7 request). Diukur
	// live: ±4 detik dari koneksi rumahan; 45 detik memberi ruang untuk panel
	// yang lebih lambat tanpa menggantung antrean download.
	spotisaverTimeout = 45 * time.Second
)

// spotisaverWire adalah objek `wire` di halaman utama: nama parameter/header
// yang dipakai API signature. Semua field bisa berganti kapan saja.
type spotisaverWire struct {
	TokenParam  string            `json:"token_param"`
	CtxParam    string            `json:"ctx_param"`
	ActionParam string            `json:"action_param"`
	SigHeader   string            `json:"sig_header"`
	ExpHeader   string            `json:"exp_header"`
	Actions     map[string]string `json:"actions"`
}

// spotisaverSignature adalah balasan /api/get_signature.php.
type spotisaverSignature struct {
	Success bool   `json:"success"`
	Token   string `json:"token"`
	Exp     int64  `json:"exp"`
}

// Konteks signature. Urutan field mengikuti yang dikirim halaman (JSON
// stringify), dan nilainya harus persis sama dengan parameter request —
// server menolak dengan "Request verification failed" bila tidak cocok.
type spotisaverPlaylistCtx struct {
	URL  string `json:"url"`
	Lang string `json:"lang"`
}

type spotisaverDownloadCtx struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	DurationMS string `json:"duration_ms"`
	Lang       string `json:"lang"`
}

type spotisaverTrack struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Artists    []string `json:"artists"`
	Album      string   `json:"album"`
	DurationMS float64  `json:"duration_ms"`
	Image      struct {
		URL string `json:"url"`
	} `json:"image"`
}

// spotisaverSession menyimpan keadaan satu rangkaian request: client dengan
// cookie jar, config wire, dan request token.
type spotisaverSession struct {
	client       *http.Client
	wire         spotisaverWire
	requestToken string
	userIP       string
}

var (
	spotisaverUserIPRe   = regexp.MustCompile(`const\s+user_ip\s*=\s*['"]([^'"]*)['"]`)
	spotisaverRequiresRe = regexp.MustCompile(`requiresVerification\s*:\s*(true|false)`)
)

// spotisaverFetch mengambil satu track lewat spotisaver.net. pageURL harus URL
// track Spotify yang sudah bersih (https://open.spotify.com/track/<id>).
func spotisaverFetch(ctx context.Context, pageURL string) (*ScrapeResult, error) {
	const engine = "spotisaver"
	sctx, cancel := context.WithTimeout(ctx, spotisaverTimeout)
	defer cancel()

	s, err := spotisaverNewSession(sctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", engine, err)
	}

	sig, err := s.sign(sctx, "get_playlist", spotisaverPlaylistCtx{URL: pageURL, Lang: spotisaverLang})
	if err != nil {
		return nil, fmt.Errorf("%s: signature playlist: %w", engine, err)
	}
	plURL := spotisaverBase + "/api/get_playlist.php?url=" + url.QueryEscape(pageURL) + "&lang=" + spotisaverLang
	raw, err := s.do(sctx, http.MethodGet, plURL, nil, sig)
	if err != nil {
		return nil, fmt.Errorf("%s: playlist: %w", engine, err)
	}
	var pl struct {
		PlaylistInfo json.RawMessage   `json:"playlist_info"`
		Tracks       []json.RawMessage `json:"tracks"`
	}
	if err := json.Unmarshal(raw, &pl); err != nil {
		return nil, fmt.Errorf("%s: playlist JSON invalid: %w", engine, err)
	}
	if len(pl.Tracks) == 0 {
		return nil, fmt.Errorf("%s: tidak ada track pada respons", engine)
	}
	var tr spotisaverTrack
	if err := json.Unmarshal(pl.Tracks[0], &tr); err != nil {
		return nil, fmt.Errorf("%s: data track invalid: %w", engine, err)
	}
	if tr.ID == "" || strings.TrimSpace(tr.Name) == "" {
		return nil, fmt.Errorf("%s: metadata track tidak lengkap", engine)
	}

	dsig, err := s.sign(sctx, "download_track", spotisaverDownloadCtx{
		ID:         tr.ID,
		Name:       strings.TrimSpace(tr.Name),
		DurationMS: strconv.FormatInt(int64(tr.DurationMS), 10),
		Lang:       spotisaverLang,
	})
	if err != nil {
		return nil, fmt.Errorf("%s: signature unduh: %w", engine, err)
	}
	// Track dikirim balik apa adanya (RawMessage) — server memvalidasi objek
	// yang sama dengan yang ia keluarkan, jadi jangan dirakit ulang dari
	// struct (field hilang = ditolak).
	body, err := json.Marshal(struct {
		Track        json.RawMessage `json:"track"`
		PlaylistInfo json.RawMessage `json:"playlist_info"`
		DownloadDir  string          `json:"download_dir"`
		FilenameTag  string          `json:"filename_tag"`
		UserIP       string          `json:"user_ip"`
		IsPremium    bool            `json:"is_premium"`
		Lang         string          `json:"lang"`
		Direct       bool            `json:"direct"`
	}{
		Track:        pl.Tracks[0],
		PlaylistInfo: pl.PlaylistInfo,
		DownloadDir:  "downloads",
		FilenameTag:  "SPOTISAVER",
		UserIP:       s.userIP,
		Lang:         spotisaverLang,
		Direct:       true,
	})
	if err != nil {
		return nil, fmt.Errorf("%s: body unduh: %w", engine, err)
	}
	raw, err = s.do(sctx, http.MethodPost, spotisaverBase+"/api/download_track.php", body, dsig)
	if err != nil {
		return nil, fmt.Errorf("%s: unduh: %w", engine, err)
	}
	var dl struct {
		Status      bool   `json:"status"`
		DownloadURL string `json:"download_url"`
		Filename    string `json:"filename"`
	}
	if err := json.Unmarshal(raw, &dl); err != nil {
		return nil, fmt.Errorf("%s: respons unduh JSON invalid: %w", engine, err)
	}
	if !dl.Status || strings.TrimSpace(dl.DownloadURL) == "" {
		return nil, fmt.Errorf("%s: tidak ada download URL", engine)
	}

	// Gate kualitas: pastikan URL masih hidup DAN berkasnya benar ber-ID3.
	// Link CDN dirotasi/dibuat per job, jadi URL mati harus melempar error
	// supaya waterfall lanjut ke musicfab — bukan dikirim sebagai audio rusak.
	if err := spotisaverVerifyAudio(sctx, dl.DownloadURL); err != nil {
		return nil, fmt.Errorf("%s: verifikasi audio: %w", engine, err)
	}

	name := strings.TrimSpace(tr.Name)
	return &ScrapeResult{
		Title:    name,
		Author:   strings.Join(tr.Artists, ", "),
		Duration: int(tr.DurationMS / 1000),
		Items: []ScrapeItem{{
			URL:   dl.DownloadURL,
			Thumb: tr.Image.URL,
			Kind:  KindAudio,
		}},
	}, nil
}

// spotisaverNewSession membuka halaman utama (cookie + config wire), lalu
// mengambil request token. Semua request berikutnya wajib memakai client ini.
func spotisaverNewSession(ctx context.Context) (*spotisaverSession, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	s := &spotisaverSession{
		client: &http.Client{Timeout: 20 * time.Second, Transport: httpClient.Transport, Jar: jar},
	}

	resp, err := s.get(ctx, spotisaverBase+"/")
	if err != nil {
		return nil, err
	}
	html := string(resp)
	if strings.Contains(html, "Just a moment") || len(html) < 10_000 {
		// Halaman challenge Cloudflare (atau halaman error) tidak memuat
		// config wire — dibedakan dari markup normal yang ±314 KB.
		return nil, fmt.Errorf("halaman utama tidak memuat config (kemungkinan challenge Cloudflare, %d byte)", len(html))
	}
	if m := spotisaverRequiresRe.FindStringSubmatch(html); m != nil && m[1] == "true" {
		return nil, fmt.Errorf("server meminta verifikasi Turnstile")
	}
	wire, err := spotisaverParseWire(html)
	if err != nil {
		return nil, err
	}
	s.wire = *wire
	s.userIP = ""
	if m := spotisaverUserIPRe.FindStringSubmatch(html); m != nil {
		s.userIP = m[1]
	}

	raw, err := s.get(ctx, spotisaverBase+"/api/get_request_token.php")
	if err != nil {
		return nil, fmt.Errorf("request token: %w", err)
	}
	var tok struct {
		Success      bool   `json:"success"`
		RequestToken string `json:"request_token"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil {
		return nil, fmt.Errorf("request token JSON invalid: %w", err)
	}
	if !tok.Success || tok.RequestToken == "" {
		return nil, fmt.Errorf("request token kosong")
	}
	s.requestToken = tok.RequestToken
	return s, nil
}

// sign meminta token signature untuk satu aksi. Konteks di-base64url (tanpa
// padding) persis seperti encodeSignatureContext di halaman.
func (s *spotisaverSession) sign(ctx context.Context, action string, ctxObj any) (*spotisaverSignature, error) {
	alias := strings.TrimSpace(s.wire.Actions[action])
	if alias == "" {
		return nil, fmt.Errorf("aksi %q tidak ada di config wire", action)
	}
	if s.wire.TokenParam == "" || s.wire.ActionParam == "" || s.wire.CtxParam == "" {
		return nil, fmt.Errorf("config wire tidak lengkap")
	}
	raw, err := json.Marshal(ctxObj)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set(s.wire.TokenParam, s.requestToken)
	q.Set(s.wire.ActionParam, alias)
	q.Set(s.wire.CtxParam, base64.RawURLEncoding.EncodeToString(raw))

	body, err := s.get(ctx, spotisaverBase+"/api/get_signature.php?"+q.Encode())
	if err != nil {
		return nil, err
	}
	var sig spotisaverSignature
	if err := json.Unmarshal(body, &sig); err != nil {
		return nil, fmt.Errorf("respons signature JSON invalid: %w", err)
	}
	if !sig.Success || sig.Token == "" || sig.Exp == 0 {
		return nil, fmt.Errorf("signature ditolak")
	}
	return &sig, nil
}

// get adalah GET dengan header browser + cookie jar sesi.
func (s *spotisaverSession) get(ctx context.Context, rawURL string) ([]byte, error) {
	return s.do(ctx, http.MethodGet, rawURL, nil, nil)
}

// do menjalankan satu request sesi (rate-limited), mengembalikan body sukses
// atau error yang memuat status + cuplikan body server.
func (s *spotisaverSession) do(ctx context.Context, method, rawURL string, payload []byte, sig *spotisaverSignature) ([]byte, error) {
	if err := rateLimiterFor("spotisaver").Wait(ctx); err != nil {
		return nil, err
	}
	var rdr io.Reader
	if payload != nil {
		rdr = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", scraperUA)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", spotisaverBase+"/")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", spotisaverBase)
	}
	if sig != nil && s.wire.SigHeader != "" && s.wire.ExpHeader != "" {
		req.Header.Set(s.wire.SigHeader, sig.Token)
		req.Header.Set(s.wire.ExpHeader, strconv.FormatInt(sig.Exp, 10))
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := readAllLimit(resp.Body, 4<<20, resp.ContentLength)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, spotisaverSnippet(body))
	}
	return body, nil
}

// spotisaverVerifyAudio memastikan URL unduhan masih hidup dan berkasnya
// diawali header ID3 (bukti tag sudah tertanam). Range 2 KB cukup: tidak
// mengunduh seluruh lagu.
func spotisaverVerifyAudio(ctx context.Context, rawURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", scraperUA)
	req.Header.Set("Range", "bytes=0-2047")
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	head, err := readAllLimit(resp.Body, 2048, resp.ContentLength)
	if err != nil {
		return err
	}
	if !bytes.HasPrefix(head, []byte("ID3")) {
		return fmt.Errorf("berkas tidak ber-ID3")
	}
	return nil
}

// spotisaverParseWire mengekstrak objek `wire` dari halaman utama. Objeknya
// JSON murni (kunci & string kutip ganda), jadi cukup ambil substring
// seimbang lalu json.Unmarshal — objek induknya memakai kutip tunggal dan
// tidak bisa di-parse utuh.
func spotisaverParseWire(html string) (*spotisaverWire, error) {
	cfg := strings.Index(html, "playlistRequestSignature")
	if cfg < 0 {
		return nil, fmt.Errorf("config signature tidak ditemukan di halaman")
	}
	raw, ok := spotisaverJSONObject(html, cfg+len("playlistRequestSignature"))
	if !ok {
		return nil, fmt.Errorf("objek wire tidak terbaca")
	}
	start := strings.Index(raw, "wire:")
	if start < 0 {
		return nil, fmt.Errorf("objek wire tidak ada")
	}
	wireRaw, ok := spotisaverJSONObject(raw, start+len("wire:"))
	if !ok {
		return nil, fmt.Errorf("objek wire tidak seimbang")
	}
	var w spotisaverWire
	if err := json.Unmarshal([]byte(wireRaw), &w); err != nil {
		return nil, fmt.Errorf("wire JSON invalid: %w", err)
	}
	if len(w.Actions) == 0 {
		return nil, fmt.Errorf("wire tanpa daftar aksi")
	}
	return &w, nil
}

// spotisaverJSONObject mengambil objek JSON seimbang pertama setelah from,
// mengikuti tanda kutip dan escape supaya kurung kurawal di dalam string tidak
// memotong objek.
func spotisaverJSONObject(s string, from int) (string, bool) {
	if from < 0 || from >= len(s) {
		return "", false
	}
	start := strings.IndexByte(s[from:], '{')
	if start < 0 {
		return "", false
	}
	start += from
	depth := 0
	inStr := false
	esc := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inStr {
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return s[start : i+1], true
			}
		}
	}
	return "", false
}

// spotisaverSnippet merapikan cuplikan body untuk pesan error (maks 200 rune).
func spotisaverSnippet(body []byte) string {
	s := strings.Join(strings.Fields(string(body)), " ")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	if s == "" {
		s = "(kosong)"
	}
	return s
}
