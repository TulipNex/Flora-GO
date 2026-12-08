package plugins

import (
	"context"
	"fmt"
	"strings"

	"wabot-go/internal/messaging/msgbuilder"
	"wabot-go/internal/store"

	whatsmeow "github.com/polymorfa/hypermeow"
)

func init() {
	registerPlugin(RegisterRichTable)
}

// RegisterRichTable mendaftarkan command `.rtable` (alias `.tabel`,
// `.richtable`) kategori Alat: mengirim tabel bergaya balasan Meta AI
// (rich response) memakai AIRichBuilder bawaan repo.
//
// Tanpa argumen -> tabel demo perbandingan powerbank.
// Dengan argumen -> tabel kustom. Baris pertama = header kolom,
// baris berikut = isi. Kolom dipisah "," , baris dipisah baris baru
// atau ";". Baris pertama boleh diawali "#" untuk judul:
//
//	.rtable #Harga Powerbank
//	Nama,Harga,Watt
//	GUKOO,92800,20W
//	Robot RT12,140250,20W
func RegisterRichTable(r *Registry) {
	r.Register(Command{
		Name:        "rtable",
		Aliases:     []string{"tabel", "richtable"},
		Description: "Kirim tabel ala Meta AI (.rtable / .tabel)",
		Category:    CategoryOwner,
		Handler:     handleRichTable,
	})
}

// rtMaxRows batas baris isi tabel kustom (di luar header).
const rtMaxRows = 20

// rtMaxCols batas kolom per tabel kustom.
const rtMaxCols = 6

const rtUsage = "Format:\n" +
	".rtable Nama,Harga,Watt;GUKOO,92800,20W;Robot,140250,20W\n" +
	"atau multi-baris (baris pertama = header):\n" +
	".rtable\nNama,Harga,Watt\nGUKOO,92800,20W\n" +
	"Baris pertama boleh diawali \"#\" untuk judul. Maksimal 20 baris, 6 kolom."

func handleRichTable(ctx context.Context, mctx *store.MessageContext) error {
	raw := strings.TrimSpace(mctx.RawArgs)

	b := msgbuilder.NewAIRich()
	b.SetFooter("Florian • Rich Table")

	if raw == "" {
		// Tabel demo: perbandingan powerbank hasil riset 7 Des 2026.
		// Sengaja 3 kolom supaya muat di layar HP tanpa geser.
		b.AddHeading("Perbandingan Powerbank")
		b.AddMarkdown("Pilihan di bawah Rp150.000, fast charging minimal 18W.")
		b.AddTable(
			[]string{"Merek", "Spek", "Harga"},
			[][]string{
				{"GUKOO", "20.000mAh • 20W", "Rp92.800"},
				{"ROBOT RT12", "10.000mAh • 20W", "Rp140.250"},
				{"Vivan VPB-M10", "10.000mAh • 18W", "Rp141.000"},
				{"Xiaomi 18W", "10.000mAh • 18W", "Rp200.000"},
			},
		)
	} else {
		title, headers, rows, err := rtParse(raw)
		if err != nil {
			return store.ReplyText(ctx, mctx, err.Error()+"\n"+rtUsage)
		}
		if title != "" {
			b.SetTitle(title)
			b.AddHeading(title)
		}
		b.AddTable(headers, rows)
	}

	// Catatan: penanda diteruskan (IsForwarded/ForwardOrigin META_AI) di
	// Build() JANGAN dilepas. Eksperimen 7 Des 2026: tanpa penanda itu
	// klien malah menampilkan placeholder "versi WhatsApp tidak
	// mendukungnya". Penanda itu yang membuat klien mengenali pesan ini
	// sebagai balasan Meta AI; tombol "Unduh" adalah gerbang verifikasi
	// tanda tangan palsu builder dan tidak bisa dihindari di format ini.
	_, err := mctx.Client.SendMessage(ctx, mctx.Chat, b.Build(), whatsmeow.SendRequestExtra{ID: whatsmeow.GenerateMessageID()})
	return err
}

// rtParse mengubah argumen mentah menjadi judul (opsional), header, dan
// baris tabel. Baris dipisah baris baru atau ";", kolom dipisah ",".
func rtParse(raw string) (title string, headers []string, rows [][]string, err error) {
	// Normalisasi: baris baru dan ";" sama-sama pemisah baris.
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, ";", "\n")

	lines := make([]string, 0)
	for _, ln := range strings.Split(raw, "\n") {
		ln = strings.TrimSpace(ln)
		if ln != "" {
			lines = append(lines, ln)
		}
	}
	if len(lines) == 0 {
		return "", nil, nil, fmt.Errorf("tabel kosong.")
	}

	if strings.HasPrefix(lines[0], "#") {
		title = strings.TrimSpace(strings.TrimPrefix(lines[0], "#"))
		lines = lines[1:]
	}
	if len(lines) == 0 {
		return "", nil, nil, fmt.Errorf("tidak ada baris tabel.")
	}

	splitCols := func(ln string) []string {
		parts := strings.Split(ln, ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		return parts
	}

	headers = splitCols(lines[0])
	if len(headers) < 2 {
		return "", nil, nil, fmt.Errorf("header butuh minimal 2 kolom.")
	}
	if len(headers) > rtMaxCols {
		return "", nil, nil, fmt.Errorf("kebanyakan kolom (maksimal %d).", rtMaxCols)
	}

	for _, ln := range lines[1:] {
		if len(rows) >= rtMaxRows {
			return "", nil, nil, fmt.Errorf("kebanyakan baris (maksimal %d).", rtMaxRows)
		}
		rows = append(rows, splitCols(ln))
	}
	if len(rows) == 0 {
		return "", nil, nil, fmt.Errorf("tabel butuh minimal 1 baris isi.")
	}
	return title, headers, rows, nil
}
