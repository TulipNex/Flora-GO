package plugins

import (
	"context"
	"fmt"
	"strings"

	"wabot-go/internal/store"

	waE2E "github.com/polymorfa/hypermeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

func init() {
	registerPlugin(RegisterThemeBubble)
}

func RegisterThemeBubble(r *Registry) {
	r.Register(Command{
		Name:        "themebubble",
		Aliases:     []string{"bubble"},
		Description: "Tema gelembung chat grup (.themebubble <skema warna>)",
		Category:    CategoryGrup,
		Handler:     handleThemeBubble,
	})
}

func themeBubbleHelp() string {
	return Help(HelpSpec{
		Title: "Tema grup: warna gelembung",
		Cmd:   "Themebubble",
		Formats: []string{
			".themebubble list",
			".themebubble <colorSchemeId>",
		},
		Params: []string{
			"list : daftar 81 colorSchemeId",
			"contoh: .themebubble Sunset-Orange",
			"contoh: .themebubble WhatsApp-Green",
		},
	})
}

// handleThemeBubble: warna gelembung (dan aksen) chat grup, dikendalikan
// colorSchemeId di ChatThemeSetting — BUKAN wallpaper. Perintah ini
// mengirim setting yang HANYA berisi colorSchemeId, tanpa wallpaper,
// supaya wallpaper grup yang sekarang tidak ikut berubah.
//
// Catatan jujur: belum terbukti di lapangan apakah klien menerapkan
// skema warna tanpa wallpaper, atau mengabaikannya / mereset wallpaper.
// Kalau hasil tes menunjukkan wallpaper ikut berubah, perbaikannya adalah
// mengirim colorSchemeId bersama wallpaper yang sedang dipakai (stock
// atau custom), bukan tanpa wallpaper.
func handleThemeBubble(ctx context.Context, mctx *store.MessageContext) error {
	// Gerbang moderasi (grup + admin/owner), pola .setpp.
	if msg := requireModGate(ctx, mctx); msg != "" {
		return store.ReplyText(ctx, mctx, msg)
	}
	if len(mctx.Args) == 0 {
		return store.ReplyText(ctx, mctx, themeBubbleHelp())
	}
	if mctx.Args[0] == "list" {
		return store.ReplyText(ctx, mctx, "Daftar colorSchemeId (81):\n"+strings.Join(themeColorSchemeIDs, "\n"))
	}
	scheme := mctx.Args[0]
	if !themeHas(themeColorSchemeIDs, scheme) {
		return store.ReplyText(ctx, mctx, "Skema tidak dikenal. Lihat daftar: .themebubble list")
	}
	setting := &waE2E.ChatThemeSetting{
		ColorSchemeID: proto.String(scheme),
	}
	if err := sendChatTheme(ctx, mctx, setting); err != nil {
		return store.ReplyText(ctx, mctx, Fail("Gagal ganti tema gelembung", err))
	}
	return store.ReplyText(ctx, mctx, fmt.Sprintf("Tema gelembung grup diganti: %s.", scheme))
}
