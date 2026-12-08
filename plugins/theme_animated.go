package plugins

import (
	"context"
	"fmt"

	"wabot-go/internal/store"

	waE2E "github.com/polymorfa/hypermeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func init() {
	registerPlugin(RegisterThemeAnim)
}

func RegisterThemeAnim(r *Registry) {
	r.Register(Command{
		Name:        "themeanim",
		Aliases:     []string{"wallanim"},
		Description: "Tema grup wallpaper bergerak (.themeanim aurora|gradient|iridescent|lavaLamp [skema] [dim])",
		Category:    CategoryGrup,
		Handler:     handleThemeAnim,
	})
}

func themeAnimHelp() string {
	return Help(HelpSpec{
		Title: "Tema grup: wallpaper bergerak",
		Cmd:   "Themeanim",
		Formats: []string{
			".themeanim <aurora|gradient|iridescent|lavaLamp> [skema warna] [dim]",
		},
		Params: []string{
			"skema : colorSchemeId, misal Sunset-Orange (opsional, default Default@Minimal)",
			"dim   : 0..1, kegelapan wallpaper (opsional, default 0)",
		},
	})
}

// handleThemeAnim: varian 3 Shared Chat Theme — wallpaper bergerak preset
// WhatsApp berdasarkan animatedWallpaperId. Tidak ada upload: server
// sudah punya animasinya, bot hanya mengirim ID-nya.
//
// Perbaikan 2026-12-07: pengiriman awal (hanya animatedWallpaperId, tanpa
// skema warna) diterima server — pesan sistem "mengubah tema obrolan"
// muncul — tapi wallpaper animasi tidak tampil di klien, sementara
// .themestock terbukti tampil. Di klien resmi, wallpaper animasi selalu
// berpasangan dengan skema warna (WhatsApp memilih warna gelembung dari
// tema); tanpa skema, klien kemungkinan tidak tahu warna apa yang harus
// dianimasikan. Karena itu perintah ini sekarang selalu mengirim
// colorSchemeId (default Default@Minimal, bisa di-override).
//
// Sisa keraguan: wallpaper animasi adalah fitur baru yang masih
// bertahap (Live, Android beta 2.26.x; iOS sudah rilis Agustus 2026).
// Kalau versi WhatsApp anggota grup belum mendukungnya, animasi tetap
// tidak tampil apa pun yang dikirim — solusinya update WhatsApp.
func handleThemeAnim(ctx context.Context, mctx *store.MessageContext) error {
	// Gerbang moderasi (grup + admin/owner), pola .setpp.
	if msg := requireModGate(ctx, mctx); msg != "" {
		return store.ReplyText(ctx, mctx, msg)
	}
	if len(mctx.Args) == 0 {
		return store.ReplyText(ctx, mctx, themeAnimHelp())
	}
	id := mctx.Args[0]
	if !themeHas(themeAnimatedWallpaperIDs, id) {
		return store.ReplyText(ctx, mctx, "ID tidak dikenal. Pilihan: gradient, iridescent, aurora, lavaLamp")
	}
	scheme := "Default@Minimal"
	dim := float32(0) // default script referensi
	for _, a := range mctx.Args[1:] {
		if d, ok := parseThemeDim(a); ok {
			dim = d
			continue
		}
		if themeHas(themeColorSchemeIDs, a) {
			scheme = a
			continue
		}
		return store.ReplyText(ctx, mctx, themeAnimHelp())
	}
	setting := &waE2E.ChatThemeSetting{
		ColorSchemeID: proto.String(scheme),
		Wallpaper: &waE2E.ChatThemeSetting_AnimatedWallpaper{AnimatedWallpaper: &waE2E.ChatAnimatedWallpaper{
			AnimatedWallpaperID: proto.String(id),
			DimLevel:            proto.Float32(dim),
		}},
	}
	if err := sendChatTheme(ctx, mctx, setting); err != nil {
		return store.ReplyText(ctx, mctx, Fail("Gagal ganti tema grup", err))
	}
	return store.ReplyText(ctx, mctx, fmt.Sprintf("Tema grup diganti: wallpaper bergerak %s, skema %s (dim %.2g).", id, scheme, dim))
}
