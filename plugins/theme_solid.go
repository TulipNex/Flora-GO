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
	registerPlugin(RegisterThemeColor)
}

func RegisterThemeColor(r *Registry) {
	r.Register(Command{
		Name:        "themecolor",
		Aliases:     []string{"wallsolid"},
		Description: "Tema grup warna polos (.themecolor <hex terang> <hex gelap> [doodle on|off])",
		Category:    CategoryGrup,
		Handler:     handleThemeColor,
	})
}

func themeColorHelp() string {
	return Help(HelpSpec{
		Title: "Tema grup: warna polos",
		Cmd:   "Themecolor",
		Formats: []string{
			".themecolor <hexTerang> <hexGelap> [doodle on|off]",
		},
		Params: []string{
			"hexTerang : warna mode terang, misal #FF69B4",
			"hexGelap  : warna mode gelap, misal #8B008B",
			"doodle    : on/off, corak doodle (opsional, default on)",
		},
	})
}

// handleThemeColor: varian 4 Shared Chat Theme — warna polos (solid color)
// dengan warna terpisah untuk mode terang dan gelap, plus doodle opsional.
// Warna dikirim sebagai ARGB (alpha FF). Tidak ada upload.
func handleThemeColor(ctx context.Context, mctx *store.MessageContext) error {
	// Gerbang moderasi (grup + admin/owner), pola .setpp.
	if msg := requireModGate(ctx, mctx); msg != "" {
		return store.ReplyText(ctx, mctx, msg)
	}
	if len(mctx.Args) < 2 {
		return store.ReplyText(ctx, mctx, themeColorHelp())
	}
	light, ok := parseThemeHex(mctx.Args[0])
	if !ok {
		return store.ReplyText(ctx, mctx, themeColorHelp())
	}
	dark, ok := parseThemeHex(mctx.Args[1])
	if !ok {
		return store.ReplyText(ctx, mctx, themeColorHelp())
	}
	doodle := true
	if len(mctx.Args) > 2 {
		switch strings.ToLower(mctx.Args[2]) {
		case "on", "1", "ya":
			doodle = true
		case "off", "0", "tidak":
			doodle = false
		default:
			return store.ReplyText(ctx, mctx, themeColorHelp())
		}
	}
	setting := &waE2E.ChatThemeSetting{
		Wallpaper: &waE2E.ChatThemeSetting_SolidColor{SolidColor: &waE2E.ChatSolidColorWallpaper{
			BackgroundLightArgb: proto.Uint32(light),
			BackgroundDarkArgb:  proto.Uint32(dark),
			IsDoodleEnabled:     proto.Bool(doodle),
			DoodleLightArgb:     proto.Uint32(0xFFFFFFFF),
			DoodleDarkArgb:      proto.Uint32(0xFF222222),
		}},
	}
	if err := sendChatTheme(ctx, mctx, setting); err != nil {
		return store.ReplyText(ctx, mctx, Fail("Gagal ganti tema grup", err))
	}
	return store.ReplyText(ctx, mctx, fmt.Sprintf("Tema grup diganti: warna polos #%06X / #%06X (doodle %v).", light&0xFFFFFF, dark&0xFFFFFF, doodle))
}
