package plugins

import (
	"bytes"
	"context"
	"image"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"wabot-go/internal/messaging"
	"wabot-go/internal/messaging/msgbuilder"
	"wabot-go/internal/store"

	whatsmeow "github.com/polymorfa/hypermeow"
)

func init() {
	registerPlugin(RegisterLatexDemo)
}

// RegisterLatexDemo mendaftarkan command `.latex` (alias `.rumus`)
// kategori Alat: demo rumus LaTeX inline di rich response Meta AI.
// Tanpa argumen -> demo dua rumus terkenal; dengan argumen ->
// render ekspresi sendiri via codecogs.
// Gambar rumus dirender teks putih (mode gelap), di-upload ke media
// WhatsApp, dan URL mmg.whatsapp.net hasil upload dipakai sebagai
// latex_image.url — mengikuti format pesan Meta AI asli.
func RegisterLatexDemo(r *Registry) {
	r.Register(Command{
		Name:        "latex",
		Aliases:     []string{"rumus"},
		Description: "Demo rumus LaTeX (.latex)",
		Category:    CategoryAlat,
		Handler:     handleLatexDemo,
	})
}

var latexHTTPClient = &http.Client{Timeout: 15 * time.Second}

func latexImageURL(latexExpr string) string {
	return "https://latex.codecogs.com/png.image?" + url.QueryEscape("\\color{white}"+latexExpr)
}

func latexItem(ctx context.Context, client *whatsmeow.Client, displayExpr, latexExpr string) msgbuilder.LatexItem {
	u := latexImageURL(latexExpr)
	w, h := 100, 100
	var png []byte
	if resp, err := latexHTTPClient.Get(u); err == nil {
		png, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if len(png) > 0 {
			if cfg, _, err := image.DecodeConfig(bytes.NewReader(png)); err == nil {
				w, h = cfg.Width, cfg.Height
			}
		}
	}
	if len(png) > 0 {
		if im, err := messaging.UploadImageMessage(ctx, client, png); err == nil && im.GetURL() != "" {
			u = im.GetURL()
		}
	}
	return msgbuilder.LatexItem{Expression: displayExpr, ImageURL: u, Width: w, Height: h}
}

func handleLatexDemo(ctx context.Context, mctx *store.MessageContext) error {
	b := msgbuilder.NewAIRich()
	b.AddHeading("Rumus LaTeX")
	expr := strings.TrimSpace(mctx.RawArgs)
	if expr == "" {
		b.AddMarkdownWithLatex(
			"Rumus terkenal: [E=mc^2] dan [x=(-b±√(b²-4ac))/2a].",
			latexItem(ctx, mctx.Client, "E=mc^2", "E=mc^2"),
			latexItem(ctx, mctx.Client, "x=(-b±√(b²-4ac))/2a", "x=\\frac{-b\\pm\\sqrt{b^2-4ac}}{2a}"),
		)
	} else {
		b.AddMarkdownWithLatex(
			"Rumus: ["+expr+"].",
			latexItem(ctx, mctx.Client, expr, expr),
		)
	}
	_, err := mctx.Client.SendMessage(ctx, mctx.Chat, b.Build(), whatsmeow.SendRequestExtra{ID: whatsmeow.GenerateMessageID()})
	return err
}
