package plugins

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"wabot-go/internal/messaging"
	"wabot-go/internal/store"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func init() {
	registerPlugin(RegisterLivePhoto)
}

// RegisterLivePhoto mendaftarkan command `.livephoto` (alias `.photolive`)
// kategori Media: mengubah video pendek menjadi Live Photo / Motion Photo
// ala iPhone — foto diam yang bisa diputar gerakannya saat ditekan lama.
//
// Port dari snippet Baileys Nixellv2 ("Photo Live", pastebin.com/VBzn3gmc):
// satu ImageMessage (induk) + satu VideoMessage (anak) yang dikaitkan lewat
// MessageAssociation MOTION_PHOTO (associationType 12) dengan parentMessageKey
// menunjuk pesan gambar, plus ContextInfo PairedMediaType MOTION_PHOTO_PARENT
// (5) di gambar dan MOTION_PHOTO_CHILD (6) di video.
//
// Cara pakai: reply ke video (atau kirim video dengan caption .livephoto),
// opsional teks caption setelah perintah:
//
//	.livephoto liburan di pantai
//
// Frame diam diambil dari frame pertama video via ffmpeg; video
// dinormalisasi dulu dengan messaging.PrepareVideoBytes seperti jalur
// downloader. Batas video 20 MB (menjaga RAM VPS 1C2G).
func RegisterLivePhoto(r *Registry) {
	r.Register(Command{
		Name:        "livephoto",
		Aliases:     []string{"photolive"},
		Description: "Ubah video jadi Live Photo / Motion Photo (.livephoto, reply ke video)",
		Category:    CategoryMedia,
		Handler:     handleLivePhoto,
	})
}

// livePhotoMaxBytes batas ukuran video yang diproses.
const livePhotoMaxBytes = 20 << 20

const livePhotoUsage = "Balas ke sebuah video dengan:\n.livephoto [caption]\natau kirim video dengan caption .livephoto [caption]"

func handleLivePhoto(ctx context.Context, mctx *store.MessageContext) error {
	vid := livePhotoResolveVideo(mctx)
	if vid == nil {
		return store.ReplyText(ctx, mctx, "Tidak ada video yang ditemukan.\n"+livePhotoUsage)
	}
	data, err := mctx.Client.Download(ctx, vid)
	if err != nil {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal mengunduh video: %v", err))
	}
	if err := messaging.CheckMediaBytes(data); err != nil {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Video tidak valid: %v", err))
	}
	if len(data) > livePhotoMaxBytes {
		return store.ReplyText(ctx, mctx, "Video terlalu besar (maksimal 20 MB).")
	}
	data, err = messaging.PrepareVideoBytes(ctx, data)
	if err != nil {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal menyiapkan video: %v", err))
	}

	still, err := livePhotoFirstFrame(ctx, data)
	if err != nil {
		// Fallback: thumbnail kecil dari helper yang sama dipakai downloader.
		still = messaging.InlineThumbForVideo(ctx, data)
		if len(still) == 0 {
			return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal mengambil frame foto dari video: %v", err))
		}
	}

	caption := strings.TrimSpace(mctx.RawArgs)

	// 1) Gambar induk (motion photo parent).
	im, err := messaging.UploadImageMessage(ctx, mctx.Client, still)
	if err != nil {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal meng-upload foto: %v", err))
	}
	im.ContextInfo = &waE2E.ContextInfo{
		PairedMediaType: waE2E.ContextInfo_MOTION_PHOTO_PARENT.Enum(),
	}
	if caption != "" {
		im.Caption = proto.String(caption)
	}
	parentID := whatsmeow.GenerateMessageID()
	if _, err := mctx.Client.SendMessage(ctx, mctx.Chat,
		&waE2E.Message{ImageMessage: im},
		whatsmeow.SendRequestExtra{ID: parentID}); err != nil {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal mengirim foto: %v", err))
	}

	// 2) Video anak, diasosiasikan ke pesan gambar.
	uploaded, err := mctx.Client.Upload(ctx, data, whatsmeow.MediaVideo)
	if err != nil {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal meng-upload video: %v", err))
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
		JPEGThumbnail:     thumb,
		ContextInfo: &waE2E.ContextInfo{
			PairedMediaType: waE2E.ContextInfo_MOTION_PHOTO_CHILD.Enum(),
		},
	}
	if len(thumb) > 0 {
		if cfg, _, cerr := image.DecodeConfig(bytes.NewReader(thumb)); cerr == nil && cfg.Width > 0 {
			vm.Width = proto.Uint32(uint32(cfg.Width))
			vm.Height = proto.Uint32(uint32(cfg.Height))
		}
	}
	assoc := &waE2E.MessageAssociation{
		AssociationType:  waE2E.MessageAssociation_MOTION_PHOTO.Enum(),
		ParentMessageKey: messaging.AlbumParentKey(mctx.Chat, parentID),
	}
	msg := &waE2E.Message{
		VideoMessage:       vm,
		MessageContextInfo: &waE2E.MessageContextInfo{MessageAssociation: assoc},
	}
	resp, err := mctx.Client.SendMessage(ctx, mctx.Chat, msg)
	if err != nil {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal mengirim video: %v", err))
	}
	store.LogOutgoing(mctx, "livephoto", caption)
	store.TrackBotMedia(string(resp.ID), msg, caption)
	return nil
}

// livePhotoResolveVideo mencari VideoMessage dari pesan yang di-reply,
// atau dari pesan perintah itu sendiri (video dengan caption .livephoto).
func livePhotoResolveVideo(mctx *store.MessageContext) *waE2E.VideoMessage {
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

// livePhotoFirstFrame mengekstrak frame pertama video sebagai JPEG
// (dipakai sebagai foto diam Live Photo). ffmpeg sudah terpasang di VPS.
func livePhotoFirstFrame(ctx context.Context, video []byte) ([]byte, error) {
	dir, err := os.MkdirTemp("", "livephoto-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	in := filepath.Join(dir, "in.mp4")
	out := filepath.Join(dir, "still.jpg")
	if err := os.WriteFile(in, video, 0o600); err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, "ffmpeg", "-y", "-v", "error",
		"-i", in, "-vframes", "1", "-q:v", "3", out)
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("ffmpeg frame: %w", err)
	}
	return os.ReadFile(out)
}
