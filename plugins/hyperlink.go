package plugins

import (
	"context"

	"wabot-go/internal/messaging/msgbuilder"
	"wabot-go/internal/store"

	whatsmeow "github.com/polymorfa/hypermeow"
)

func init() {
	registerPlugin(RegisterHyperlinkDemo)
}

// RegisterHyperlinkDemo mendaftarkan command `.hlink` (alias `.hyperlink`)
// kategori Alat: demo hyperlink inline di rich response Meta AI.
// Tanpa footer, sesuai permintaan demo.
func RegisterHyperlinkDemo(r *Registry) {
	r.Register(Command{
		Name:        "hlink",
		Aliases:     []string{"hyperlink"},
		Description: "Demo hyperlink inline (.hlink)",
		Category:    CategoryAlat,
		Handler:     handleHyperlinkDemo,
	})
}

func handleHyperlinkDemo(ctx context.Context, mctx *store.MessageContext) error {
	b := msgbuilder.NewAIRich()
	b.AddHeading("Hyperlink Inline")
	b.AddMarkdownWithLinks(
		"Ini contoh tautan di dalam teks: [Nixel] dan [MessageBuilder V4.7]. Ketuk teksnya untuk membuka tautan.",
		msgbuilder.HyperlinkItem{Text: "Nixel", URL: "https://nixel.dev/"},
		msgbuilder.HyperlinkItem{Text: "MessageBuilder V4.7", URL: "https://gist.github.com/ValdazGT"},
	)
	_, err := mctx.Client.SendMessage(ctx, mctx.Chat, b.Build(), whatsmeow.SendRequestExtra{ID: whatsmeow.GenerateMessageID()})
	return err
}
