package plugins

import (
	"context"
	"fmt"
	"strings"
	"time"

	"wabot-go/internal/config"
	"wabot-go/internal/external"
	"wabot-go/internal/identity"
	"wabot-go/internal/logfmt"
	"wabot-go/internal/messaging"
	"wabot-go/internal/store"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/types"
	"github.com/polymorfa/hypermeow/types/events"
)

// Pencarian Spotify: `.sp <judul>` → daftar bernomor → pilih via
// `.sp <angka>` atau reply angka polos. Port alur downloader-spotify.js
// (minus tombol interactive — teks saja). Track SAJA, tanpa album/playlist
// dan tanpa lirik (keputusan owner).

const (
	spSearchLimit = 5
	spPickTTL     = 5 * time.Minute
)

type spPendingResult struct {
	tracks []external.SpotifyTrack
	query  string
}

var spPending = newPendingStore[*spPendingResult](spPickTTL)

// normPendingJID menormalisasi string JID ke bare (tanpa device/AD), supaya
// flip format pengirim tidak menghilangkan hasil pick yang tersimpan.
func normPendingJID(raw string) string {
	if jid, err := types.ParseJID(raw); err == nil && !jid.IsEmpty() {
		return jid.ToNonAD().String()
	}
	return raw
}

// pendingKey membangun kunci pending pick chat|sender ternormalisasi.
func pendingKey(chat, sender string) string {
	return normPendingJID(chat) + "|" + normPendingJID(sender)
}

// pendingAltSenders mengembalikan bentuk alt sender yang ternormalisasi
// (SenderAlt event + resolve store LID↔PN, di luar bentuk primer) — untuk
// penyimpanan ganda hasil pick, supaya flip format di tengah sesi
// pilih-angka tetap ketemu (pola G7).
func pendingAltSenders(mctx *store.MessageContext) []string {
	primary := ""
	if !mctx.Sender.IsEmpty() {
		primary = mctx.Sender.ToNonAD().String()
	}
	var alt types.JID
	if mctx.RawEvt != nil {
		alt = mctx.RawEvt.Info.SenderAlt
	}
	all := identity.Strings(context.Background(), mctx.Client, mctx.Sender, alt)
	out := make([]string, 0, len(all))
	for _, s := range all {
		if s != primary {
			out = append(out, s)
		}
	}
	return out
}

func spPendingSet(chat, sender string, tracks []external.SpotifyTrack, query string) {
	spPending.Set(chat, sender, &spPendingResult{tracks: tracks, query: query})
}

// spPendingConsume mengambil + menghapus (sekali pakai — anti double-download).
func spPendingConsume(chat, sender string) *spPendingResult {
	v, _ := spPending.Consume(chat, sender)
	return v
}

func spPendingPeek(chat, sender string) (*spPendingResult, time.Time) {
	v, at, _ := spPending.Peek(chat, sender)
	return v, at
}

// isSpotifyURLArg true kalau argumen pertama terlihat seperti URL Spotify
// (jalur lama: langsung download). Selain itu = kata kunci pencarian.
func isSpotifyURLArg(arg string) bool {
	a := strings.ToLower(strings.TrimSpace(arg))
	if strings.HasPrefix(a, "http://") || strings.HasPrefix(a, "https://") {
		return true
	}
	return strings.Contains(a, "open.spotify.com") || strings.Contains(a, "spotify.link")
}

// spotifyPlatform mencari deskriptor platform spotify untuk reuse downloadAndSend.
func spotifyPlatform() *dlPlatform {
	for i := range dlPlatforms {
		if dlPlatforms[i].command == "spotify" {
			p := dlPlatforms[i]
			return &p
		}
	}
	return nil
}

func formatSpotifySearchList(query string, tracks []external.SpotifyTrack) string {
	var sb strings.Builder
	sb.WriteString(Title("Spotify Search") + "\n\n")
	fmt.Fprintf(&sb, "Hasil pencarian untuk \"%s\" :\n\n", query)
	for i, t := range tracks {
		name := strings.TrimSpace(t.Name)
		if name == "" {
			name = "-"
		}
		artists := strings.TrimSpace(t.Artists)
		if artists == "" {
			artists = "-"
		}
		dur := strings.TrimSpace(t.DurationFmt)
		if dur == "" {
			dur = "-"
		}
		fmt.Fprintf(&sb, "*[%d]* ```%s```\n> %s - %s\n", i+1, name, artists, dur)
		if i < len(tracks)-1 {
			sb.WriteString("\n")
		}
	}
	sb.WriteString("\n_Ketik nomor urut yang ingin anda unduh._")
	return sb.String()
}

// handleSpotifySearch menjalankan pencarian + menyimpan pending. Async supaya
// event loop tidak terblokir (pola sama dengan handleDownload).
func handleSpotifySearch(ctx context.Context, mctx *store.MessageContext, query string) error {
	query = strings.TrimSpace(query)
	if query == "" {
		return store.ReplyText(ctx, mctx, "Sertakan URL atau judul lagu. Contoh: .sp https://open.spotify.com/... atau .sp about you")
	}
	status, err := sendDlStatus(ctx, mctx, "Mencari lagu, tunggu sebentar...")
	if err != nil {
		return err
	}
	_ = status
	go func() {
		bg := context.Background()
		tracks, serr := external.SearchSpotify(bg, query, spSearchLimit)
		if serr != nil {
			_ = store.ReplyText(bg, mctx, fmt.Sprintf("Lagu tidak ditemukan. Coba kata kunci lain. (%v)", serr))
			return
		}
		spPendingSet(mctx.Chat.String(), mctx.Sender.String(), tracks, query)
		for _, alt := range pendingAltSenders(mctx) {
			spPendingSet(mctx.Chat.String(), alt, tracks, query)
		}
		// Hasil dikirim sebagai carousel album art; gagal (mis. cover
		// tidak bisa diunduh) = fallback ke daftar teks lama. Pilihan
		// angka 1-5 tetap jalan karena pending sudah disimpan.
		if err := sendSpotifyCarousel(bg, mctx, query, tracks); err != nil {
			logfmt.Warn("spotify: carousel gagal (%v), fallback daftar teks.\n", err)
			_ = store.ReplyText(bg, mctx, formatSpotifySearchList(query, tracks))
		}
	}()
	return nil
}

// formatSpotifyCaption membangun caption cover art sebelum audio dikirim:
// *Judul* + quote Artis/Album/Durasi/Rilis (tahun saja, "-" bila kosong).
func formatSpotifyCaption(t *external.SpotifyTrack) string {
	name := strings.TrimSpace(t.Name)
	if name == "" {
		name = "-"
	}
	artists := strings.TrimSpace(t.Artists)
	if artists == "" {
		artists = "-"
	}
	album := strings.TrimSpace(t.Album)
	if album == "" {
		album = "-"
	}
	dur := strings.TrimSpace(t.DurationFmt)
	if dur == "" {
		dur = "-"
	}
	year := strings.TrimSpace(t.ReleaseYear)
	if year == "" {
		year = "-"
	}
	return fmt.Sprintf("*%s*\n> Artis : %s\n> Album : %s\n> Durasi : %s\n> Rilis : %s",
		name, artists, album, dur, year)
}

// resolveSpotifyMeta melengkapi meta untuk cover+caption. Track pending dari
// hasil pencarian sudah membawa semua kecuali tahun rilis — cukup 1 panggilan
// GetSpotifyTrack; gagal = pakai apa adanya (tahun "-"). Untuk URL langsung,
// ID diekstrak dari URL lalu meta penuh diambil; gagal total = nil (pemanggil
// lanjut audio-only diam-diam).
func resolveSpotifyMeta(ctx context.Context, rawURL string, hint *external.SpotifyTrack) *external.SpotifyTrack {
	id := external.SpotifyIDFromURL(rawURL)
	if id == "" && hint != nil {
		id = strings.TrimSpace(hint.ID)
	}
	if id == "" {
		return nil
	}
	meta, err := external.GetSpotifyTrack(ctx, id)
	if err != nil {
		logfmt.Warn("spotify: meta track %s gagal (%v), lanjut tanpa cover.\n", id, err)
		if hint != nil && strings.TrimSpace(hint.ID) != "" {
			cpy := *hint
			return &cpy
		}
		return nil
	}
	return meta
}

// Prefix id tombol lirik pada cover unduhan Spotify. Bentuknya sejajar dengan
// kartu Shazam: track ID Spotify ditanam di id, jadi tap tidak bergantung
// pending/TTL — daftar lirik baru dibuat saat tombol ditekan.
const (
	spotifyLyricPlainPrefix  = "spotify:lrc:"
	spotifyLyricSyncedPrefix = "spotify:lrcs:"
)

// spotifyCoverButtons merakit tombol lirik untuk cover unduhan. Kosong bila
// track ID tidak valid: tanpa ID query lrclib tidak bisa dibangun.
func spotifyCoverButtons(id string) []messaging.NFButton {
	id = strings.TrimSpace(id)
	if !shazamTrackIDRe.MatchString(id) {
		return nil
	}
	return []messaging.NFButton{
		messaging.QuickReply(spotifyLyricPlainPrefix+id, "Lirik plain"),
		messaging.QuickReply(spotifyLyricSyncedPrefix+id, "Lirik sinkron"),
	}
}

// sendSpotifyCover mengunduh cover art + mengirimnya sebagai SATU bubble
// album art: header gambar + caption + 2 tombol lirik (bila track ID ada),
// pola yang sama dengan kartu Shazam. Tanpa track ID / upload header gagal =
// fallback foto + caption biasa (perilaku lama). Gagal di titik mana pun tetap
// skip DIAM-DIAM (log saja), pemanggil langsung lanjut ke audio — audio tetap
// bubble terakhir dan album art hanya tampil sekali.
func sendSpotifyCover(ctx context.Context, mctx *store.MessageContext, meta *external.SpotifyTrack) {
	if meta == nil || strings.TrimSpace(meta.CoverURL) == "" {
		return
	}
	data, err := external.DownloadBytes(ctx, strings.TrimSpace(meta.CoverURL))
	if err != nil || len(data) == 0 {
		logfmt.Warn("spotify: unduh cover gagal (%v)\n", err)
		return
	}
	caption := formatSpotifyCaption(meta)
	btns := spotifyCoverButtons(meta.ID)
	if len(btns) > 0 {
		if im, uerr := messaging.UploadImageMessage(ctx, mctx.Client, data); uerr == nil {
			t := messaging.NFText{Body: caption, Footer: config.BotName, HeaderImage: im}
			if serr := messaging.SendNativeFlow(ctx, mctx, t, "spotify-cover", caption, btns...); serr == nil {
				return
			} else {
				logfmt.Warn("spotify: kirim cover bertombol gagal (%v)\n", serr)
			}
		} else {
			logfmt.Warn("spotify: upload cover header gagal (%v)\n", uerr)
		}
	}
	if serr := sendDlBytesImage(ctx, mctx, data, caption); serr != nil {
		logfmt.Warn("spotify: kirim cover gagal (%v)\n", serr)
	}
}

// downloadSpotifyAndSend adalah jalur khusus Spotify: cover+caption DULU
// (bila sendCover), audio KEMUDIAN. Dipakai URL langsung, pilihan pencarian,
// dan autodownload (semuanya bermuara di downloadAndSend). hint diisi dari
// track pending bila ada (hemat fetch), nil untuk URL langsung/autodownload.
//
// sendCover=false dipakai kartu Shazam: album art sudah dikirim sebagai header
// kartu, jadi jalur unduhan tidak boleh mengirim cover kedua — sekaligus
// melewati resolveSpotifyMeta (tidak ada yang membutuhkannya di sana).
func downloadSpotifyAndSend(ctx context.Context, mctx *store.MessageContext, rawURL string, p *dlPlatform, audioOnly bool, status types.MessageID, hint *external.SpotifyTrack, sendCover bool) error {
	if sendCover {
		if meta := resolveSpotifyMeta(ctx, rawURL, hint); meta != nil {
			sendSpotifyCover(ctx, mctx, meta)
		}
	}
	res, err := fetchScraper(ctx, p, rawURL, audioOnly)
	if err != nil {
		logfmt.Warn("downloader: semua scraper gagal (%v)\n", err)
		return err
	}
	// Satu baris penanda engine: tanpa ini tidak terlihat apakah spotisaver
	// dipakai atau waterfall jatuh ke musicfab/gateway.
	logfmt.Info("spotify: engine=%s\n", res.Source)
	if serr := sendScrapeResult(ctx, mctx, res, status); serr != nil {
		// Link CDN spotisaver hanya berlaku ±16 menit dan bisa dipindah host
		// setelah job lain, sementara hasil fetch di-cache 5 menit. Bila
		// unduhan dari hasil cache gagal, ulangi SEKALI dengan hasil segar
		// (rantai penuh, jadi bisa juga jatuh ke musicfab/gateway).
		if res.Source == "spotisaver" {
			if fresh, ferr := external.FetchSpotifyFresh(ctx, rawURL); ferr == nil {
				logfmt.Warn("spotify: unduhan spotisaver gagal (%v), ulangi dengan hasil segar (%s)\n", serr, fresh.Source)
				return sendScrapeResult(ctx, mctx, fresh, status)
			}
		}
		return serr
	}
	return nil
}

// startSpotifyTrackDownload mengunduh satu track hasil pencarian via jalur
// download lama (spotisaver → musicfab → Flora Gateway). Konsumsi dlSem +
// status seperti handleDownload.
func startSpotifyTrackDownload(mctx *store.MessageContext, track external.SpotifyTrack) {
	bg := context.Background()
	p := spotifyPlatform()
	if p == nil {
		_ = store.ReplyText(bg, mctx, "Platform spotify tidak terdaftar.")
		return
	}
	select {
	case dlSem <- struct{}{}:
		defer func() { <-dlSem }()
	default:
		_ = store.ReplyText(bg, mctx, "Antrean download penuh (maks 2 bersamaan), coba lagi sebentar.")
		return
	}
	status, err := sendDlStatus(bg, mctx, "Mengunduh, tunggu sebentar...")
	if err != nil {
		logfmt.Warn("spotify-search: gagal kirim status (%v)\n", err)
		return
	}
	rawURL := "https://open.spotify.com/track/" + track.ID
	if rerr := downloadSpotifyAndSend(bg, mctx, rawURL, p, true, status, &track, true); rerr != nil {
		logfmt.Warn("spotify: unduh track gagal (%v)\n", rerr)
		_ = store.ReplyText(bg, mctx, "Gagal mengunduh lagu, coba lagi sebentar.")
	}
}

// trySpotifyNumberPick mencoba menafsir arg/angka sebagai pilihan hasil
// pencarian. Mengembalikan (ditangani, pesanError). PesanError non-kosong
// berarti angka di luar range → balas panduan, bukan download.
func trySpotifyNumberPick(mctx *store.MessageContext, numText string) (bool, string) {
	n, ok := parsePlainPickIndex(numText)
	if !ok {
		return false, ""
	}
	pend, _ := spPendingPeek(mctx.Chat.String(), mctx.Sender.String())
	if pend == nil {
		return false, ""
	}
	if n < 1 || n > len(pend.tracks) {
		return true, fmt.Sprintf("Pilih angka 1-%d dari hasil \"%s\".", len(pend.tracks), pend.query)
	}
	track := pend.tracks[n-1]
	// Konsumsi SETELAH valid (pilihan sah) — angka salah tidak menghanguskan daftar.
	spPendingConsume(mctx.Chat.String(), mctx.Sender.String())
	go startSpotifyTrackDownload(mctx, track)
	return true, ""
}

// CheckSpotifyPick mencegat pesan NON-command berupa angka polos saat ada
// hasil pencarian pending dari pengirim yang sama. true = ditangani (setop,
// jangan ke AI). Guard: angka saja + pending aktif + pengirim sama.
func CheckSpotifyPick(client *whatsmeow.Client, evt *events.Message, text string) bool {
	n, ok := parsePlainPickIndex(text)
	if !ok {
		return false
	}
	pend, _ := spPendingPeek(evt.Info.Chat.String(), evt.Info.Sender.String())
	if pend == nil {
		return false
	}
	if n < 1 || n > len(pend.tracks) {
		return false // bukan untuk kita — biar AI/moderasi yang urus
	}
	// Pending lain yang lebih baru menang — biar angkanya ke sana.
	if lrcNewerThanSpotify(evt.Info.Chat.String(), evt.Info.Sender.String()) {
		return false
	}
	track := pend.tracks[n-1]
	spPendingConsume(evt.Info.Chat.String(), evt.Info.Sender.String())
	mctx := &store.MessageContext{Client: client, Chat: evt.Info.Chat, Sender: evt.Info.Sender, RawEvt: evt}
	go startSpotifyTrackDownload(mctx, track)
	return true
}
