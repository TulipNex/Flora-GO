package plugins

import (
	"context"
	"fmt"
	"strings"

	"wabot-go/internal/config"
	"wabot-go/internal/external"
	"wabot-go/internal/logfmt"
	"wabot-go/internal/messaging"
	"wabot-go/internal/messaging/msgbuilder"
	"wabot-go/internal/store"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/proto/waE2E"
	"github.com/polymorfa/hypermeow/types/events"
)

// Carousel hasil pencarian Spotify: `.spotify <judul>` → 5 kartu album art
// (satu per lagu), tiap kartu dengan 3 tombol quick reply: Unduh, Lirik,
// Lirik sinkron. ID lagu Spotify ditanam di id tombol, jadi tap tidak
// bergantung pada pending/TTL (pola yang sama dengan tombol lirik di cover
// unduhan dan tombol Unduh di kartu Shazam).
//
// Pelajaran dari .carousel: tiap kartu WAJIB punya header image — kartu
// tanpa gambar jatuh jadi placeholder "versi WhatsApp tidak mendukung".
// Karena itu lagu yang cover-nya gagal diunduh/di-upload dilewati; kalau
// kartu yang jadi kurang dari 2, pemanggil fallback ke daftar teks lama
// (dan pilihan angka 1-5 tetap jalan, karena pending tetap disimpan).
const spotifyDownloadPrefix = "spotify:dl:"

// sendSpotifyCarousel mengirim hasil pencarian sebagai carousel album art.
// Mengembalikan error bila kartu yang berhasil dibuat kurang dari 2.
func sendSpotifyCarousel(ctx context.Context, mctx *store.MessageContext, query string, tracks []external.SpotifyTrack) error {
	carousel := msgbuilder.NewCarousel()
	carousel.SetFooter(config.BotName)
	carousel.SetBody(fmt.Sprintf("🎵 *Spotify Search*\nHasil untuk \"%s\" — geser kartunya, ketuk tombol di lagu yang kamu mau.", query))

	cards := 0
	for _, t := range tracks {
		id := strings.TrimSpace(t.ID)
		if id == "" {
			continue
		}
		img, err := spCarouselCover(ctx, mctx, t.CoverURL)
		if err != nil {
			logfmt.Warn("spotify: cover %s gagal (%v), lagu dilewati dari carousel.\\n", id, err)
			continue
		}
		title := strings.TrimSpace(t.Name)
		if title == "" {
			title = "-"
		}
		if len(title) > 80 {
			title = title[:77] + "..."
		}
		artists := strings.TrimSpace(t.Artists)
		if artists == "" {
			artists = "-"
		}
		meta := artists
		album := strings.TrimSpace(t.Album)
		dur := strings.TrimSpace(t.DurationFmt)
		if album != "" || dur != "" {
			meta += "\n" + strings.TrimSpace(album+" • "+dur)
		}
		carousel.AddCard(msgbuilder.NewCard().
			SetTitle(title).
			SetBody(meta).
			SetHeaderImage(img).
			AddQuickReply(spotifyDownloadPrefix+id, "Unduh").
			AddQuickReply(spotifyLyricPlainPrefix+id, "Lirik").
			AddQuickReply(spotifyLyricSyncedPrefix+id, "Lirik sinkron"))
		cards++
	}
	if cards < 2 {
		return fmt.Errorf("hanya %d kartu dengan cover yang berhasil dibuat", cards)
	}
	if _, err := store.SendMessage(ctx, mctx, carousel.Build(), whatsmeow.SendRequestExtra{ID: whatsmeow.GenerateMessageID()}); err != nil {
		return err
	}
	store.LogOutgoing(mctx, "spotify-carousel", query)
	return nil
}

// spCarouselCover mengunduh cover art lalu meng-upload-nya sebagai
// ImageMessage siap header kartu (pola caroFetchHeaderImage).
func spCarouselCover(ctx context.Context, mctx *store.MessageContext, coverURL string) (*waE2E.ImageMessage, error) {
	coverURL = strings.TrimSpace(coverURL)
	if coverURL == "" {
		return nil, fmt.Errorf("cover URL kosong")
	}
	data, err := external.DownloadBytes(ctx, coverURL)
	if err != nil || len(data) == 0 {
		return nil, fmt.Errorf("unduh cover gagal: %v", err)
	}
	jpeg := messaging.HeaderJPEG(data, 1600, 85)
	if len(jpeg) == 0 {
		return nil, fmt.Errorf("cover tidak bisa dibaca (butuh JPEG/PNG/GIF/WebP)")
	}
	return messaging.UploadImageMessage(ctx, mctx.Client, jpeg)
}

// CheckSpotifyDownloadTap mencegat tap tombol "Unduh" pada kartu carousel
// hasil Spotify (id "spotify:dl:<trackID>"), lalu mengunduh lagunya lewat
// jalur download Spotify yang sama dengan pilihan angka. true = ditangani.
func CheckSpotifyDownloadTap(client *whatsmeow.Client, evt *events.Message) bool {
	id, ok := nativeFlowTapID(evt)
	if !ok {
		return false
	}
	if !strings.HasPrefix(id, spotifyDownloadPrefix) {
		return false
	}
	ctx := context.Background()
	mctx := &store.MessageContext{Client: client, Chat: evt.Info.Chat, Sender: evt.Info.Sender, RawEvt: evt}
	trackID := strings.TrimSpace(strings.TrimPrefix(id, spotifyDownloadPrefix))
	if !shazamTrackIDRe.MatchString(trackID) {
		_ = store.ReplyText(ctx, mctx, "Tombol unduh tidak valid, cari lagunya ulang.")
		return true
	}
	go startSpotifyTrackDownload(mctx, external.SpotifyTrack{ID: trackID})
	return true
}
