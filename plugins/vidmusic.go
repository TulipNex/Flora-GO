package plugins

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"strings"
	"time"

	"wabot-go/internal/external"
	"wabot-go/internal/messaging"
	"wabot-go/internal/store"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func init() {
	registerPlugin(RegisterVidMusic)
}

// RegisterVidMusic mendaftarkan command `.vidmusic` (alias `.anotasi`)
// kategori Media: balas ke sebuah video, bot mengirim ulang video itu
// dengan anotasi musik tertanam (embeddedMusic) — badge lagu di atas video
// yang bisa diketuk untuk melihat kanal artisnya.
//
// Port dari cuplikan Baileys yang Mitra kirim 7 Des 2026: satu
// InteractiveAnnotation menutupi seluruh frame (polygon 0,0–1000,1000),
// shouldSkipConfirmation, embeddedAction, dan EmbeddedContent berisi
// EmbeddedMusic (title/author/artistAttribution). Medianya dipakai ulang
// dari video yang di-reply (gaya forward: URL + mediaKey asli), jadi
// tidak perlu upload ulang; kalau field media-nya kosong, jatuh ke
// download + upload ulang lewat jalur downloader.
//
// Dua cara pakai:
//
//	.vidmusic                     → lagunya dikenali otomatis dari audio
//	                                video lewat Shazam bawaan bot
//	.vidmusic Judul Lagu | Nama Artis
//	.vidmusic Judul Lagu | Nama Artis | https://whatsapp.com/channel/...
//
// Catatan jujur: songId/musicContentMediaId katalog musik WhatsApp tidak
// diisi (bot tidak punya akses katalognya) — badge menampilkan judul dan
// artis, tapi ketuk-untuk-memutar lagunya mungkin tidak jalan. Dan mode
// otomatis hanya jalan kalau Shazam mengenali lagunya: audio orisinal
// TikTok ("original sound") atau sulih suara biasanya TIDAK dikenali,
// karena bukan lagu komersial — kalau begitu, isi manual saja.
func RegisterVidMusic(r *Registry) {
	r.Register(Command{
		Name:        "vidmusic",
		Aliases:     []string{"anotasi"},
		Description: "Kirim ulang video dengan anotasi musik (.vidmusic [Judul | Artis])",
		Category:    CategoryMedia,
		Handler:     handleVidMusic,
	})
}

const vidMusicUsage = "Balas ke sebuah video dengan:\n.vidmusic — kenali lagunya otomatis dari audio video\n.vidmusic Judul Lagu | Nama Artis\n.vidmusic Judul Lagu | Nama Artis | https://whatsapp.com/channel/..."

func handleVidMusic(ctx context.Context, mctx *store.MessageContext) error {
	src := vidMusicResolveVideo(mctx)
	if src == nil {
		return store.ReplyText(ctx, mctx, "Tidak ada video yang ditemukan.\n"+vidMusicUsage)
	}

	// Tanpa argumen: kenali lagu dari audio video lewat Shazam (async,
	// mengikuti pola .shazam supaya handler tidak tertahan).
	if strings.TrimSpace(mctx.RawArgs) == "" {
		if err := store.ReplyText(ctx, mctx, "Mengenali lagu dari video, tunggu sebentar…"); err != nil {
			return err
		}
		go vidMusicAuto(context.Background(), mctx, src)
		return nil
	}

	title, author, attribution, ok := vidMusicParseArgs(mctx.RawArgs)
	if !ok {
		return store.ReplyText(ctx, mctx, "Judul lagu wajib diisi.\n"+vidMusicUsage)
	}
	return vidMusicSend(ctx, mctx, src, title, author, attribution)
}

// vidMusicAuto mengenali lagu dari trek audio video lewat Shazam, lalu
// mengirim video beranotasi dengan judul/artis hasil pengenalan.
func vidMusicAuto(ctx context.Context, mctx *store.MessageContext, src *waE2E.VideoMessage) {
	data, err := mctx.Client.Download(ctx, src)
	if err != nil {
		_ = store.ReplyText(ctx, mctx, "Video ini sudah tidak bisa diunduh lagi (tautan medianya kedaluwarsa).\nKirim ulang videonya, lalu balas pesan video yang baru itu dengan .vidmusic")
		return
	}
	if len(data) == 0 || len(data) > livePhotoMaxBytes {
		_ = store.ReplyText(ctx, mctx, "Video kosong atau terlalu besar (maksimal 20 MB).")
		return
	}
	samples, err := external.DecodeAudioPCM16K(ctx, data, true)
	if err != nil {
		_ = store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal membaca audio video: %v", err))
		return
	}
	track, err := external.RecognizeShazam(ctx, samples)
	if err != nil || track == nil || strings.TrimSpace(track.Title) == "" {
		_ = store.ReplyText(ctx, mctx, "Lagunya tidak dikenali Shazam (mungkin audio orisinal / sulih suara).\nTulis manual:\n.vidmusic Judul Lagu | Nama Artis")
		return
	}
	if err := vidMusicSend(ctx, mctx, src, track.Title, track.Artist, ""); err != nil {
		_ = store.ReplyText(ctx, mctx, fmt.Sprintf("Lagu dikenali: %s — %s, tapi gagal mengirim: %v", track.Title, track.Artist, err))
	}
}

// vidMusicSend mengirim ulang video dengan anotasi musik.
func vidMusicSend(ctx context.Context, mctx *store.MessageContext, src *waE2E.VideoMessage, title, author, attribution string) error {
	vm, err := vidMusicBuildMessage(ctx, mctx, src)
	if err != nil {
		return fmt.Errorf("gagal menyiapkan video: %w", err)
	}
	vm.Annotations = []*waE2E.InteractiveAnnotation{vidMusicAnnotation(title, author, attribution)}

	resp, err := mctx.Client.SendMessage(ctx, mctx.Chat, &waE2E.Message{VideoMessage: vm})
	if err != nil {
		return fmt.Errorf("gagal mengirim video: %w", err)
	}
	store.LogOutgoing(mctx, "vidmusic", title)
	store.TrackBotMedia(string(resp.ID), &waE2E.Message{VideoMessage: vm}, title)
	return nil
}

// vidMusicParseArgs memecah argumen "Judul | Artis | link-kanal".
func vidMusicParseArgs(raw string) (title, author, attribution string, ok bool) {
	parts := strings.Split(strings.TrimSpace(raw), "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	if len(parts) == 0 || parts[0] == "" {
		return "", "", "", false
	}
	title = parts[0]
	if len(parts) > 1 {
		author = parts[1]
	}
	if len(parts) > 2 {
		attribution = parts[2]
	}
	return title, author, attribution, true
}

// vidMusicAnnotation merakit anotasi musik sepenuh frame, mengikuti
// cuplikan Baileys aslinya.
func vidMusicAnnotation(title, author, attribution string) *waE2E.InteractiveAnnotation {
	pts := [][2]float64{{0, 0}, {1000, 0}, {1000, 1000}, {0, 1000}}
	vertices := make([]*waE2E.Point, 0, len(pts))
	for _, p := range pts {
		x, y := p[0], p[1]
		vertices = append(vertices, &waE2E.Point{X: &x, Y: &y})
	}
	music := &waE2E.EmbeddedMusic{
		Title:             proto.String(title),
		Author:            proto.String(author),
		ArtistAttribution: proto.String(attribution),
		CountryBlocklist:  []byte{},
		IsExplicit:        proto.Bool(false),
	}
	return &waE2E.InteractiveAnnotation{
		Action:                 &waE2E.InteractiveAnnotation_EmbeddedAction{EmbeddedAction: true},
		PolygonVertices:        vertices,
		ShouldSkipConfirmation: proto.Bool(true),
		EmbeddedContent: &waE2E.EmbeddedContent{
			Content: &waE2E.EmbeddedContent_EmbeddedMusic{EmbeddedMusic: music},
		},
	}
}

// vidMusicResolveVideo mencari VideoMessage dari pesan yang di-reply,
// atau dari pesan perintah itu sendiri (video dengan caption .vidmusic).
func vidMusicResolveVideo(mctx *store.MessageContext) *waE2E.VideoMessage {
	if mctx == nil || mctx.RawEvt == nil {
		return nil
	}
	if q := store.UnwrapMessage(store.ExtractQuotedMessage(mctx.RawEvt)); q != nil {
		if vid := q.GetVideoMessage(); vid != nil {
			return vid
		}
	}
	if msg := store.UnwrapMessage(mctx.RawEvt.Message); msg != nil {
		if vid := msg.GetVideoMessage(); vid != nil {
			return vid
		}
	}
	return nil
}

// vidMusicBuildMessage merakit VideoMessage dari video yang di-reply.
// Jalur utama: pakai ulang field media aslinya (URL + mediaKey, gaya
// forward). Kalau field pentingnya kosong, unduh lalu upload ulang.
func vidMusicBuildMessage(ctx context.Context, mctx *store.MessageContext, src *waE2E.VideoMessage) (*waE2E.VideoMessage, error) {
	if src.GetURL() != "" && len(src.GetMediaKey()) > 0 {
		vm := &waE2E.VideoMessage{
			URL:               proto.String(src.GetURL()),
			DirectPath:        proto.String(src.GetDirectPath()),
			MediaKey:          src.GetMediaKey(),
			MediaKeyTimestamp: proto.Int64(src.GetMediaKeyTimestamp()),
			Mimetype:          proto.String(src.GetMimetype()),
			FileEncSHA256:     src.GetFileEncSHA256(),
			FileSHA256:        src.GetFileSHA256(),
			FileLength:        proto.Uint64(src.GetFileLength()),
			Seconds:           proto.Uint32(src.GetSeconds()),
			Width:             proto.Uint32(src.GetWidth()),
			Height:            proto.Uint32(src.GetHeight()),
			JPEGThumbnail:     src.GetJPEGThumbnail(),
			Caption:           proto.String(src.GetCaption()),
		}
		if vm.Mimetype == nil || *vm.Mimetype == "" {
			vm.Mimetype = proto.String("video/mp4")
		}
		return vm, nil
	}

	data, err := mctx.Client.Download(ctx, src)
	if err != nil {
		return nil, fmt.Errorf("video ini sudah tidak bisa diunduh lagi (tautan medianya kedaluwarsa) — kirim ulang videonya lalu balas pesan yang baru")
	}
	if err := messaging.CheckMediaBytes(data); err != nil {
		return nil, err
	}
	if len(data) > livePhotoMaxBytes {
		return nil, fmt.Errorf("video terlalu besar (maksimal 20 MB)")
	}
	data, err = messaging.PrepareVideoBytes(ctx, data)
	if err != nil {
		return nil, err
	}
	uploaded, err := mctx.Client.Upload(ctx, data, whatsmeow.MediaVideo)
	if err != nil {
		return nil, err
	}
	thumb := messaging.InlineThumbForVideo(ctx, data)
	vm := &waE2E.VideoMessage{
		URL:               proto.String(uploaded.URL),
		DirectPath:        proto.String(uploaded.DirectPath),
		MediaKey:          uploaded.MediaKey,
		MediaKeyTimestamp: proto.Int64(time.Now().Unix()),
		Mimetype:          proto.String("video/mp4"),
		FileEncSHA256:     uploaded.FileEncSHA256,
		FileSHA256:        uploaded.FileSHA256,
		FileLength:        proto.Uint64(uploaded.FileLength),
		Caption:           proto.String(src.GetCaption()),
		JPEGThumbnail:     thumb,
	}
	if len(thumb) > 0 {
		if cfg, _, cerr := image.DecodeConfig(bytes.NewReader(thumb)); cerr == nil && cfg.Width > 0 {
			vm.Width = proto.Uint32(uint32(cfg.Width))
			vm.Height = proto.Uint32(uint32(cfg.Height))
		}
	}
	return vm, nil
}
