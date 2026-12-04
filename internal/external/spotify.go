package external

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// FetchSpotify mengambil audio Spotify via waterfall: spotisaver → musicfab →
// Flora Gateway. spotisaver mengembalikan berkas yang SUDAH ber-ID3 dengan
// album/artis/tahun benar dan APIC 640x640 (cover resmi Spotify), jadi tag
// tidak perlu ditulis bot dan cover di file sama dengan cover di chat.
// musicfab tetap cadangan pertama karena cepat & ringan, tapi berkasnya
// membawa tag bawaan YouTube (judul "… (Official Lyric Video)", APIC frame
// video 500x500). Gateway cadangan terakhir: audionya match YouTube (SaveTube)
// tanpa tag sama sekali, tetapi bisa menyelamatkan unduhan saat keduanya down.
//
// Hasil disimpan di scrapeCache 5 menit. Itu masih aman: link CDN spotisaver
// berlaku ±16 menit. Pemanggil yang tetap gagal mengunduh bisa meminta hasil
// segar lewat FetchSpotifyFresh (lihat downloadSpotifyAndSend).
func FetchSpotify(ctx context.Context, pageURL string) (*ScrapeResult, error) {
	return scrapeCache.GetOrLoad(ctx, pageURL, func(ctx context.Context) (*ScrapeResult, error) {
		return fetchSpotifyChain(ctx, pageURL)
	})
}

// FetchSpotifyFresh menjalankan rantai Spotify TANPA cache. Dipakai saat hasil
// cache ternyata sudah mati (link CDN spotisaver kedaluwarsa/dipindah host).
func FetchSpotifyFresh(ctx context.Context, pageURL string) (*ScrapeResult, error) {
	return fetchSpotifyChain(ctx, pageURL)
}

// fetchSpotifyChain adalah isi waterfall Spotify tanpa lapisan cache.
func fetchSpotifyChain(ctx context.Context, pageURL string) (*ScrapeResult, error) {
	id := extractSpotifyID(pageURL)
	clean := ""
	if id != "" {
		clean = "https://open.spotify.com/track/" + id
	}
	errSpotisaver := "tanpa track ID"
	errMusicfab := "tanpa track ID"

	if id != "" {
		if res, err := spotisaverFetch(ctx, clean); err == nil {
			res.Source = "spotisaver"
			return res, nil
		} else {
			errSpotisaver = err.Error()
		}

		if res, err := musicfabFetch(ctx, id); err == nil {
			res.Source = "musicfab"
			return res, nil
		} else {
			errMusicfab = err.Error()
		}
	}

	// spotify.link / URL tanpa ID track hanya bisa lewat gateway.
	if res, err := FloraFetchSpotify(ctx, pageURL); err == nil {
		return res, nil
	} else {
		return nil, fmt.Errorf("spotify gagal semua: spotisaver: %s | musicfab: %s | gateway: %v",
			errSpotisaver, errMusicfab, err)
	}
}

var spotifyIDRe = regexp.MustCompile(`track/([a-zA-Z0-9]+)`)

// SpotifyIDFromURL mengekstrak ID track dari URL Spotify (dipakai plugins
// untuk resolve meta sebelum kirim cover+caption).
func SpotifyIDFromURL(pageURL string) string { return extractSpotifyID(pageURL) }

func extractSpotifyID(pageURL string) string {
	if m := spotifyIDRe.FindStringSubmatch(pageURL); m != nil {
		return m[1]
	}
	parts := strings.Split(strings.Trim(pageURL, "/"), "/")
	last := parts[len(parts)-1]
	var clean strings.Builder
	for _, r := range last {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			clean.WriteRune(r)
		}
	}
	if clean.Len() > 10 {
		return clean.String()
	}
	return ""
}

// --- musicfab (cadangan pertama) ---

func musicfabFetch(ctx context.Context, trackID string) (*ScrapeResult, error) {
	const engine = "musicfab"
	var r struct {
		Data *struct {
			Metadata *struct {
				Name     string `json:"name"`
				Artist   string `json:"artist"`
				Image    string `json:"image"`
				Download string `json:"download"`
				Duration string `json:"duration"`
			} `json:"metadata"`
		} `json:"data"`
	}
	body := `{"url":"https://open.spotify.com/track/` + trackID + `"}`
	headers := map[string]string{
		"Content-Type": "application/json",
		"Origin":       "https://musicfab.io",
		"Referer":      "https://musicfab.io/",
	}
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := postJSONBody(tctx, engine, "https://musicfab.io/api/spotify", body, headers, &r); err != nil {
		return nil, err
	}
	if r.Data == nil || r.Data.Metadata == nil || r.Data.Metadata.Download == "" {
		return nil, fmt.Errorf("%s: tidak ada download URL", engine)
	}
	m := r.Data.Metadata
	dl := strings.TrimSpace(m.Download)
	switch {
	case strings.HasPrefix(dl, "http://"), strings.HasPrefix(dl, "https://"):
	case strings.HasPrefix(dl, "/"):
		// API musicfab mengembalikan path relatif untuk audionya.
		dl = "https://musicfab.io" + dl
	default:
		return nil, fmt.Errorf("%s: download URL tidak dikenal (%q)", engine, dl)
	}
	return &ScrapeResult{
		Title:  m.Name,
		Author: m.Artist,
		Items:  []ScrapeItem{{URL: dl, Thumb: m.Image, Kind: KindAudio}},
	}, nil
}

// postJSONBody POST body JSON mentah dan decode JSON ke v.
func postJSONBody(ctx context.Context, engine, rawURL, body string, headers map[string]string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, strings.NewReader(body))
	if err != nil {
		return fmt.Errorf("%s: %w", engine, err)
	}
	req.Header.Set("User-Agent", scraperUA)
	for k, val := range headers {
		req.Header.Set(k, val)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", engine, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s: HTTP %d", engine, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("%s: %w", engine, err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: JSON invalid: %w", engine, err)
	}
	return nil
}
