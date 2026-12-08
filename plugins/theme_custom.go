package plugins

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"wabot-go/internal/store"

	waE2E "github.com/polymorfa/hypermeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func init() {
	registerPlugin(RegisterThemeCustom)
}

// Batas ukuran wallpaper custom: script referensi mengunggah gambar
// 1080x1920 (ratusan KB). 5 MB memberi ruang untuk foto HP tanpa
// membebani upload MMS.
const themeCustomMaxBytes = 5 << 20

func RegisterThemeCustom(r *Registry) {
	r.Register(Command{
		Name:        "themecustom",
		Aliases:     []string{"wallcustom"},
		Description: "Tema grup dari gambar sendiri (.themecustom reply/kirim gambar atau .themecustom <url> [dim])",
		Category:    CategoryGrup,
		Handler:     handleThemeCustom,
	})
}

func themeCustomHelp() string {
	return Help(HelpSpec{
		Title: "Tema grup: wallpaper custom",
		Cmd:   "Themecustom",
		Formats: []string{
			".themecustom <reply gambar>",
			".themecustom <kirim gambar + caption>",
			".themecustom <url gambar> [dim]",
			".themecustom [dim] <reply gambar>",
		},
		Params: []string{
			"dim : 0..1, kegelapan wallpaper (opsional, default 0)",
		},
	})
}

// handleThemeCustom: varian 1 Shared Chat Theme — wallpaper dari gambar
// sendiri. Gambar diunggah lewat UploadChatWallpaper (HKDF "WhatsApp Chat
// Wallpaper Keys" + MMS path "chat-wallpaper-image"), lalu dikirim sebagai
// ChatThemeSetting customImage. Dieksekusi sinkron seperti .setpp.
func handleThemeCustom(ctx context.Context, mctx *store.MessageContext) error {
	// Gerbang moderasi (grup + admin/owner), pola .setpp.
	if msg := requireModGate(ctx, mctx); msg != "" {
		return store.ReplyText(ctx, mctx, msg)
	}
	// Argumen: [url] [dim] atau [dim] saja. setppSourceBytes sudah
	// menangani jalur URL (Args[0] http) + reply/caption.
	dim := float32(0)
	for _, a := range mctx.Args {
		if strings.HasPrefix(a, "http") {
			continue
		}
		d, ok := parseThemeDim(a)
		if !ok {
			return store.ReplyText(ctx, mctx, themeCustomHelp())
		}
		dim = d
	}
	imgBytes, err := setppSourceBytes(ctx, mctx)
	if err != nil {
		if errors.Is(err, errSetppNoMedia) {
			return store.ReplyText(ctx, mctx, themeCustomHelp())
		}
		return store.ReplyText(ctx, mctx, err.Error())
	}
	if len(imgBytes) > themeCustomMaxBytes {
		return store.ReplyText(ctx, mctx, "Gambar terlalu besar (maks 5 MB untuk wallpaper).")
	}
	resp, err := mctx.Client.UploadChatWallpaper(ctx, imgBytes)
	if err != nil {
		return store.ReplyText(ctx, mctx, Fail("Gagal upload wallpaper", err))
	}
	setting := &waE2E.ChatThemeSetting{
		Wallpaper: &waE2E.ChatThemeSetting_CustomImage{CustomImage: &waE2E.ChatCustomImageWallpaper{
			DirectPath:    proto.String(resp.DirectPath),
			MediaKey:      resp.MediaKey,
			FileEncSHA256: resp.FileEncSHA256,
			FileSHA256:    resp.FileSHA256,
			DimLevel:      proto.Float32(dim),
		}},
	}
	if err := sendChatTheme(ctx, mctx, setting); err != nil {
		return store.ReplyText(ctx, mctx, Fail("Gagal ganti tema grup", err))
	}
	return store.ReplyText(ctx, mctx, fmt.Sprintf("Tema grup diganti: wallpaper custom (dim %.2g).", dim))
}
