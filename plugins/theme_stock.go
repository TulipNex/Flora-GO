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
	registerPlugin(RegisterThemeStock)
}

func RegisterThemeStock(r *Registry) {
	r.Register(Command{
		Name:        "themestock",
		Aliases:     []string{"wallstock"},
		Description: "Tema grup dari wallpaper bawaan WA (.themestock <id> [skema warna] [dim])",
		Category:    CategoryGrup,
		Handler:     handleThemeStock,
	})
}

func themeStockHelp() string {
	return Help(HelpSpec{
		Title: "Tema grup: wallpaper stock",
		Cmd:   "Themestock",
		Formats: []string{
			".themestock list",
			".themestock schemes",
			".themestock <stockImageId> [colorSchemeId] [dim]",
		},
		Params: []string{
			"list   : daftar 57 stockImageId",
			"schemes: daftar 81 colorSchemeId",
			"dim    : 0..1, kegelapan wallpaper (opsional, default 0.5)",
		},
	})
}

// handleThemeStock: varian 2 Shared Chat Theme — wallpaper bawaan WhatsApp
// berdasarkan stockImageId, dengan colorSchemeId opsional. Tidak ada
// upload: server sudah punya gambarnya, bot hanya mengirim ID-nya.
func handleThemeStock(ctx context.Context, mctx *store.MessageContext) error {
	// Gerbang moderasi (grup + admin/owner), pola .setpp.
	if msg := requireModGate(ctx, mctx); msg != "" {
		return store.ReplyText(ctx, mctx, msg)
	}
	if len(mctx.Args) == 0 {
		return store.ReplyText(ctx, mctx, themeStockHelp())
	}
	switch mctx.Args[0] {
	case "list":
		return store.ReplyText(ctx, mctx, "Daftar stockImageId (57):\n"+strings.Join(themeStockImageIDs, "\n"))
	case "schemes":
		return store.ReplyText(ctx, mctx, "Daftar colorSchemeId (81):\n"+strings.Join(themeColorSchemeIDs, "\n"))
	}
	stockID := mctx.Args[0]
	if !themeHas(themeStockImageIDs, stockID) {
		return store.ReplyText(ctx, mctx, "stockImageId tidak dikenal. Lihat daftar: .themestock list")
	}
	dim := float32(0.5) // default script referensi
	var scheme *string
	for _, a := range mctx.Args[1:] {
		if d, ok := parseThemeDim(a); ok {
			dim = d
			continue
		}
		if themeHas(themeColorSchemeIDs, a) {
			s := a
			scheme = &s
			continue
		}
		return store.ReplyText(ctx, mctx, themeStockHelp())
	}
	setting := &waE2E.ChatThemeSetting{
		ColorSchemeID: scheme,
		Wallpaper: &waE2E.ChatThemeSetting_StockImage{StockImage: &waE2E.ChatStockImageWallpaper{
			StockImageID: proto.String(stockID),
			DimLevel:     proto.Float32(dim),
		}},
	}
	if err := sendChatTheme(ctx, mctx, setting); err != nil {
		return store.ReplyText(ctx, mctx, Fail("Gagal ganti tema grup", err))
	}
	out := fmt.Sprintf("Tema grup diganti: wallpaper stock %s (dim %.2g).", stockID, dim)
	if scheme != nil {
		out = fmt.Sprintf("Tema grup diganti: wallpaper stock %s, skema %s (dim %.2g).", stockID, *scheme, dim)
	}
	return store.ReplyText(ctx, mctx, out)
}
