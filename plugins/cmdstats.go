package plugins

import (
	"context"
	"fmt"
	"strings"
	"time"

	"wabot-go/internal/store"
)

func init() {
	registerPlugin(RegisterCmdstats)
}

// RegisterCmdstats mendaftarkan .cmdstats (owner): statistik pemakaian
// command bot dari tabel command_stats.
func RegisterCmdstats(r *Registry) {
	r.Register(Command{
		Name:        "cmdstats",
		Aliases:     []string{"cmdstat"},
		Description: "Statistik pemakaian command bot (owner)",
		Category:    CategoryOwner,
		Handler:     handleCmdstats,
	})
}

func handleCmdstats(ctx context.Context, mctx *store.MessageContext) error {
	if msg := requireOwner(mctx); msg != "" {
		return store.ReplyText(ctx, mctx, msg)
	}
	stats, err := store.TopCommands(ctx, 15)
	if err != nil {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal baca statistik: %v", err))
	}
	if len(stats) == 0 {
		return store.ReplyText(ctx, mctx, "Belum ada command yang tercatat.")
	}
	var b strings.Builder
	b.WriteString("Statistik command (terlaris):\n")
	for i, s := range stats {
		last := "-"
		if s.LastUsed > 0 {
			last = time.Unix(s.LastUsed, 0).Format("02-01 15:04")
		}
		fmt.Fprintf(&b, "%d. .%s — %dx, terakhir %s\n", i+1, s.Command, s.Count, last)
	}
	return store.ReplyText(ctx, mctx, b.String())
}
