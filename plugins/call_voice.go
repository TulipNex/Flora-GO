package plugins

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/proto/waE2E"
	"github.com/polymorfa/hypermeow/types"
	"github.com/purpshell/meowcaller"
	"github.com/purpshell/meowcaller/diag"
	"github.com/rs/zerolog"
	"google.golang.org/protobuf/proto"

	"wabot-go/internal/identity"
	"wabot-go/internal/logfmt"
	"wabot-go/internal/store"
	"wabot-go/internal/timex"
)

// callClient membungkus whatsmeow.Client untuk fitur panggilan WhatsApp.
// Diisi oleh InitCallClient, dipanggil dari main.go SEBELUM waClient.Connect().
var callClient *meowcaller.Client

// waClientForCalls adalah client whatsmeow mentah untuk pengiriman progres
// dan eksekusi jadwal (yang tidak punya MessageContext). Diisi bersamaan
// dengan callClient di InitCallClient.
var waClientForCalls *whatsmeow.Client

func init() {
	registerPlugin(RegisterCall)
}

// InitCallClient memasang meowcaller di atas whatsmeow client.
// PENTING: harus dipanggil SEBELUM waClient.Connect(), karena meowcaller perlu
// memasang interceptor <call>/<ack> sebelum receive loop whatsmeow mulai jalan.
//
// Diagnostik opt-in (default MATI, jadi produksi tetap senyap):
//   - CALL_LOG=info|debug|trace  : log siklus panggilan meowcaller ke console
//     dan data/call-diag/meowcaller.log (tanpa nilai = mati).
//   - CALL_DIAG=1|true|<dir>     : recorder diag meowcaller (JSONL per kategori,
//     berisi detail wire RTP/SRTP/relay — file developer, hapus setelah selesai).
//     Nilai "1"/"true" memakai data/call-diag.
func InitCallClient(wa *whatsmeow.Client) {
	waClientForCalls = wa
	var opts []meowcaller.Option
	if logger, ok := initCallLogger(); ok {
		opts = append(opts, meowcaller.WithLogger(logger))
	}
	if rec := initCallDiag(); rec != nil {
		opts = append(opts, meowcaller.WithDiagnostics(rec))
	}
	callClient = meowcaller.NewClient(wa, opts...)

	callClient.OnIncomingCall(func(call *meowcaller.Call) {
		logfmt.Call("Panggilan masuk dari %s — ditolak otomatis (tidak ada auto-answer)\n", call.Peer().String())
		if err := call.Reject(); err != nil {
			logfmt.Error("Gagal menolak panggilan dari %s: %v\n", call.Peer().String(), err)
		}
	})
}

// callDiagDir adalah folder artefak diagnostik panggilan (gitignored, di data/).
const callDiagDir = "data/call-diag"

// callDiagMarker menandai diagnostik panggilan aktif tanpa perlu menyentuh
// .env/run.sh di panel: cukup buat file data/call-diag/enable. Env var tetap
// menang, jadi produksi bisa mematikan paksa dengan CALL_LOG=0 / CALL_DIAG=0.
func callDiagMarker() bool {
	_, err := os.Stat(filepath.Join(callDiagDir, "enable"))
	return err == nil
}

// minLevelWriter meneruskan hanya event >= min ke writer dasarnya. Dipakai
// untuk memisahkan terminal dan file: terminal cukup WARN/ERROR (bersih),
// file menyimpan level penuh untuk debug.
type minLevelWriter struct {
	min zerolog.Level
	w   io.Writer
}

func (m minLevelWriter) Write(p []byte) (int, error) { return m.w.Write(p) }

func (m minLevelWriter) WriteLevel(l zerolog.Level, p []byte) (int, error) {
	if l < m.min {
		return len(p), nil
	}
	return m.w.Write(p)
}

// initCallLogger memasang logger zerolog untuk meowcaller bila CALL_LOG diisi.
// Level kosong = fitur mati (library tetap zerolog.Nop, tanpa biaya).
//
// Terminal hanya menerima WARN/ERROR; detail siklus panggilan (INFO/DEBUG)
// tetap ditulis ke data/call-diag/meowcaller.log. Buffer console panel pendek,
// jadi file itulah tempat membaca jejak lengkap saat mendiagnosis kegagalan.
// Timestamp memakai zona bot (timex) supaya sejajar dengan blok MESSAGE;
// zerolog default memakai jam lokal panel (UTC).
func initCallLogger() (zerolog.Logger, bool) {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("CALL_LOG")))
	switch raw {
	case "":
		if !callDiagMarker() {
			return zerolog.Nop(), false
		}
		raw = "info"
	case "0", "off", "false":
		return zerolog.Nop(), false
	}
	level, err := zerolog.ParseLevel(raw)
	if err != nil || level == zerolog.NoLevel {
		level = zerolog.InfoLevel
	}
	zerolog.TimestampFunc = timex.Now

	format := zerolog.ConsoleWriter{NoColor: true, TimeFormat: "15:04:05"}
	console := format
	console.Out = os.Stderr
	writers := []io.Writer{minLevelWriter{min: zerolog.WarnLevel, w: console}}

	logPath := ""
	if err := os.MkdirAll(callDiagDir, 0o755); err == nil {
		if f, ferr := os.OpenFile(filepath.Join(callDiagDir, "meowcaller.log"),
			os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); ferr == nil {
			file := format
			file.Out = f
			writers = append(writers, file)
			logPath = filepath.Join(callDiagDir, "meowcaller.log")
		}
	}
	logger := zerolog.New(zerolog.MultiLevelWriter(writers...)).
		Level(level).With().Timestamp().Logger()
	if logPath != "" {
		logfmt.Call("Log panggilan aktif: terminal WARN/ERROR, detail level %s di %s.\n", level.String(), logPath)
	} else {
		logfmt.Warn("Log panggilan aktif tanpa file (gagal membuka %s); terminal WARN/ERROR.\n", callDiagDir)
	}
	return logger, true
}

// initCallDiag membuat recorder diag meowcaller bila CALL_DIAG diisi. Nilai
// "1"/"true" memakai data/call-diag; selain itu dianggap path folder.
func initCallDiag() *diag.Recorder {
	raw := strings.TrimSpace(os.Getenv("CALL_DIAG"))
	if raw == "" {
		if !callDiagMarker() {
			return nil
		}
		raw = "1"
	}
	if raw == "0" || strings.EqualFold(raw, "off") || strings.EqualFold(raw, "false") {
		return nil
	}
	dir := raw
	if raw == "1" || strings.EqualFold(raw, "true") {
		dir = callDiagDir
	}
	rec, err := diag.NewRecorder(dir)
	if err != nil {
		logfmt.Warn("Gagal membuat recorder diag panggilan %q: %v\n", dir, err)
		return nil
	}
	logfmt.Call("Diagnostik wire panggilan aktif: %s (berisi kunci/media mentah, hapus setelah selesai).\n", dir)
	return rec
}

// RegisterCall mendaftarkan command ".voicecall" (alias ".call") KHUSUS
// OWNER untuk melakukan panggilan suara WhatsApp. Target bisa mention
// (@user), reply pesan target, atau nomor langsung (bebas format: 628xxx,
// 0822..., +62 822-1111-2222).
// Bentuk ".voicecall <target>|<jam>" (mis. "12.50", zona waktu bot)
// menjadwalkan panggilan pada jam tersebut hari ini (atau besok kalau jam
// itu sudah lewat).
// Aset suara tersimpan bisa dipanggil dengan "#keyword": ".voicecall @user
// #intro" (kelola via ".voicecall save|del|list").
// Jadwal disimpan in-memory saja — hilang kalau bot restart.
func RegisterCall(r *Registry) {
	r.Register(Command{
		Name:        "voicecall",
		Aliases:     []string{"call"},
		Description: "Panggil suara WhatsApp (owner). .voicecall @user / 628xxx (+|<jam> jadwal, +<save|del|list> <kw>)",
		Category:    CategoryOwner,
		Handler: func(ctx context.Context, mctx *store.MessageContext) error {
			if msg := requireOwner(mctx); msg != "" {
				return store.ReplyText(ctx, mctx, msg)
			}
			if callClient == nil {
				return store.ReplyText(ctx, mctx, "Fitur call belum aktif.")
			}

			// Subcommand manajemen jadwal: ".voicecall jadwal" dan
			// ".voicecall cancel <id>" dicek SEBELUM resolve target supaya
			// kata-katanya tidak dianggap nomor telepon. ".voicecall list"
			// = daftar ASET suara (lihat call_assets.go).
			if len(mctx.Args) > 0 {
				switch strings.ToLower(strings.TrimSpace(mctx.Args[0])) {
				case "jadwal":
					return handleCallList(ctx, mctx)
				case "cancel":
					return handleCallCancel(ctx, mctx)
				case "save":
					return handleVoiceAssetSave(ctx, mctx)
				case "del":
					return handleCallAssetDel(ctx, mctx, callAssetAudio, "voicecall")
				case "list":
					return handleCallAssetList(ctx, mctx, callAssetAudio, "voicecall")
				}
			}

			// Pisahkan "|<jam>" dulu dari teks MENTAH (RawArgs) supaya nomor
			// ber-spasi seperti "+62 822-1111-2222" tidak terpecah Args.
			raw := strings.TrimSpace(mctx.RawArgs)
			if raw == "" && len(mctx.Args) > 0 {
				raw = strings.Join(mctx.Args, " ")
			}
			// Penanda aset "#keyword" diambil dulu supaya tidak ikut
			// dianggap bagian nomor telepon.
			raw, keyword := splitAssetKeyword(raw)
			parts := strings.SplitN(raw, "|", 2)
			targetText := strings.TrimSpace(parts[0])

			// Tanpa target apa pun (bukan mention/reply/nomor) -> bantuan,
			// bukan pesan "format salah" yang terkesan error.
			if noCallTarget(mctx, targetText) {
				return store.ReplyText(ctx, mctx, voiceCallHelp())
			}

			target, err := resolveCallTarget(ctx, mctx, targetText)
			if err != nil {
				return store.ReplyText(ctx, mctx, ErrMsg("Voice Call", err.Error()))
			}

			// Tidak ada "|" -> panggil langsung dengan progres satu bubble
			if len(parts) == 1 {
				return doCall(ctx, mctx, target, keyword)
			}

			// Aset suara belum didukung untuk panggilan terjadwal (fase 2:
			// butuh kolom di tabel scheduled_calls).
			if keyword != "" {
				return store.ReplyText(ctx, mctx, ErrMsg("Voice Call", "Aset #keyword belum didukung untuk panggilan terjadwal — panggil langsung tanpa |jam."))
			}

			// Ada "|<jam>" -> jadwalkan PERSISTEN (tahan restart, lihat
			// ScheduleCall). Konfirmasi ke peminta, progres menyusul di
			// chat ini saat waktunya tiba.
			at, err := ParseJam(strings.TrimSpace(parts[1]))
			if err != nil {
				return store.ReplyText(ctx, mctx, ErrMsg("Voice Call", fmt.Sprintf("Format jam salah: %v. Contoh: .voicecall 628123456789|12.50", err)))
			}
			if _, err := ScheduleCall(mctx.Chat, target, at); err != nil {
				return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal menyimpan jadwal: %v", err))
			}

			return store.ReplyText(ctx, mctx, fmt.Sprintf(
				"Panggilan ke %s dijadwalkan pukul %s %s (%s lagi, tersimpan — tahan restart).",
				target, at.Format("15:04"), timex.Name(), time.Until(at).Round(time.Second),
			))
		},
	})
}

// noCallTarget true bila tidak ada target yang bisa dipakai sama sekali:
// teks kosong, tanpa mention, dan bukan reply. Dipakai menampilkan blok
// bantuan (bukan error) saat command dipanggil tanpa argumen.
func noCallTarget(mctx *store.MessageContext, targetText string) bool {
	return strings.TrimSpace(targetText) == "" &&
		len(mctx.MentionedJIDs()) == 0 &&
		mctx.QuotedParticipant() == ""
}

// voiceCallHelp adalah blok bantuan command .voicecall.
func voiceCallHelp() string {
	return "*Voice Call*\n\n" +
		"`Call`\n" +
		"Format : .voicecall <target> <asset>\n\n" +
		"```Target : @user • number • reply\n" +
		"Asset : #keyword • reply```\n\n" +
		"`Jadwal`\n" +
		"Format : .voicecall <target>|<waktu>\n\n" +
		"```Waktu : HH.MM```\n\n" +
		"`Asset`\n" +
		"Format : .voicecall <action> [keyword]\n\n" +
		"```Action : save • del • list\n" +
		"Keyword : random word```"
}

// resolveCallTarget menentukan nomor HP tujuan panggilan. Prioritas:
// mention langsung, lalu nomor yang DIKETIK, baru reply pesan target.
// Mengembalikan nomor bersih (digit + kode negara, mis. "62822...").
//
// Nomor ketikan sengaja menang atas quoted participant: pada .videocall
// pengguna hampir selalu reply sebuah video (sumber gambar) sambil mengetik
// nomor tujuan — penulis video itu (sering bot sendiri) tidak boleh menimpa
// target, karena dulu memicu false "tidak bisa menelepon diri sendiri".
// Reply-pesan-tanpa-nomor (mis. .voicecall) tetap menelpon penulisnya.
func resolveCallTarget(ctx context.Context, mctx *store.MessageContext, targetText string) (string, error) {
	if mentioned := mctx.MentionedJIDs(); len(mentioned) > 0 {
		if jid, err := types.ParseJID(mentioned[0]); err == nil {
			return ResolveCallPhone(ctx, mctx, jid)
		}
	}
	if targetText != "" {
		if jid, err := ParsePhoneToJID(targetText); err == nil {
			return jid.User, nil
		}
	}
	if quoted := mctx.QuotedParticipant(); quoted != "" {
		if jid, err := types.ParseJID(quoted); err == nil {
			return ResolveCallPhone(ctx, mctx, jid)
		}
	}
	if targetText == "" {
		return "", fmt.Errorf("tag @user, reply pesan target, atau sertakan nomor")
	}
	jid, err := ParsePhoneToJID(targetText)
	if err != nil {
		return "", err
	}
	return jid.User, nil
}

// ResolveCallPhone mengubah JID target (hasil mention/reply, bisa PN maupun
// LID) menjadi nomor HP yang bisa dihubungi meowcaller. Dipakai command
// .voicecall DAN tool AI make_call supaya aturannya identik: PN langsung dipakai,
// LID di-resolve dulu via participant grup, lalu via pemetaan LID↔PN
// whatsmeow. Gagal resolve = error jelas, bukan nomor ngawur yang ditelpon.
func ResolveCallPhone(ctx context.Context, mctx *store.MessageContext, target types.JID) (string, error) {
	bare := target.ToNonAD()
	if bare.IsEmpty() {
		return "", fmt.Errorf("target tidak valid")
	}
	if bare.Server == types.DefaultUserServer {
		return bare.User, nil
	}
	if mctx.IsGroup() {
		if info, err := mctx.GroupInfo(ctx); err == nil {
			for _, p := range info.Participants {
				if store.ParticipantMatchesJID(p, target) && !p.PhoneNumber.IsEmpty() {
					return p.PhoneNumber.User, nil
				}
			}
		}
	}
	if pn, ok := identity.ResolvePN(ctx, mctx.Client, target, types.JID{}); ok {
		return pn.User, nil
	}
	return "", fmt.Errorf("nomor HP target tidak ditemukan (hanya %s yang tersedia)", bare.User)
}

// normPhoneDigits mengambil digit nomor HP + normalisasi awalan 0 lokal
// jadi 62 (format Indonesia). Dipakai pembanding nomor bot vs target.
func normPhoneDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	d := b.String()
	if strings.HasPrefix(d, "0") {
		d = "62" + d[1:]
	}
	return d
}

// IsBotPhoneTarget true bila nomor target adalah nomor bot sendiri (nomor
// login di Store.ID, ATAU LID bot di Store.LID) — memakai identitas ganda
// seperti store.IsBotJID supaya akun LID-based ikut terdeteksi (false-negative
// lebih baik ditangkap), dan mencatat log alasan penolakan supaya kasus
// "kenapa ditolak" gampang didiagnosis.
// Fail-open bila identitas bot belum diketahui (belum login): loloskan +
// catat, jangan blokir buta.
func IsBotPhoneTarget(client *whatsmeow.Client, phone string) bool {
	want := normPhoneDigits(phone)
	if want == "" {
		return false
	}
	if client == nil || client.Store == nil {
		return false
	}
	var botPN, botLID string
	if id := client.Store.ID; id != nil {
		botPN = normPhoneDigits(id.ToNonAD().User)
	}
	if lid := client.Store.LID; !lid.IsEmpty() {
		botLID = normPhoneDigits(lid.ToNonAD().User)
	}
	if botPN == "" && botLID == "" {
		logfmt.Warn("IsBotPhoneTarget: identitas bot belum diketahui, lewatkan cek nomor bot.\n")
		return false
	}
	if want == botPN || (botLID != "" && want == botLID) {
		logfmt.Warn("IsBotPhoneTarget: MENOLAK %s — sama dengan identitas bot (PN=%s LID=%s).\n", want, botPN, botLID)
		return true
	}
	return false
}

// ParseJam mem-parsing format "HH.MM" (mis. "12.50") menjadi waktu absolut
// dalam zona aktif timex (env BOT_TIMEZONE, nama IANA mis. Asia/Makassar). Kalau jam itu
// sudah lewat hari ini, dijadwalkan untuk besok.
// Di-export supaya tool AI make_call memakai aturan jadwal yang SAMA PERSIS
// dengan command .voicecall (tidak ada duplikasi parsing jam).
// (Dahulu bernama ParseJamWITA — nama lama menyesatkan karena zona tidak
// lagi terpaku WITA.)
func ParseJam(jamStr string) (time.Time, error) {
	hm := strings.SplitN(jamStr, ".", 2)
	if len(hm) != 2 {
		return time.Time{}, fmt.Errorf("gunakan format HH.MM, contoh 12.50")
	}

	hour, err := strconv.Atoi(hm[0])
	if err != nil || hour < 0 || hour > 23 {
		return time.Time{}, fmt.Errorf("jam tidak valid: %q", hm[0])
	}
	minute, err := strconv.Atoi(hm[1])
	if err != nil || minute < 0 || minute > 59 {
		return time.Time{}, fmt.Errorf("menit tidak valid: %q", hm[1])
	}

	now := timex.Now()
	target := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, timex.Zone())

	if !target.After(now) {
		target = target.AddDate(0, 0, 1) // sudah lewat -> jadwalkan besok
	}

	return target, nil
}

// callProgress melacak satu panggilan keluar untuk dilaporkan ke chat dalam
// SATU bubble yang diedit tiap status berubah (bukan banyak bubble baru).
// Callback meowcaller bisa datang dari goroutine berbeda, jadi semua akses
// state dikunci mutex.
type callProgress struct {
	mu         sync.Mutex
	client     *whatsmeow.Client
	chat       types.JID
	msgID      types.MessageID
	phone      string
	acceptedAt time.Time
	ended      bool
	// audioKeyword adalah aset suara "#keyword" yang diputar saat target mengangkat.
	audioKeyword string
	// audioSrc adalah sumber audio langsung (misal dari reply audio/VN/video).
	audioSrc meowcaller.AudioSource
	// audioPath adalah path file audio sementara yang harus dibersihkan saat call selesai.
	audioPath string
	// endKind adalah klasifikasi akhir panggilan (audit eskalasi-ditolak):
	// diisi di onEnd supaya pemanggil yang menunggu (CallAndWait) bisa
	// membedakan "ditolak" (user merespons → berhenti) dari "tak terjawab".
	endKind CallEndKind
}

// CallEndKind mengklasifikasikan akhir sebuah panggilan keluar.
type CallEndKind string

const (
	// CallEndAnswered: target mengangkat (user merespons).
	CallEndAnswered CallEndKind = "diangkat"
	// CallEndRejected: target menolak (user merespons — setara dijawab
	// untuk eskalasi: tidak perlu menelepon lagi).
	CallEndRejected CallEndKind = "ditolak"
	// CallEndMissed: tak terjawab/timeout (boleh coba lagi).
	CallEndMissed CallEndKind = "tak-terjawab"
	// CallEndUnknown: tak diketahui (error/gagal awal).
	CallEndUnknown CallEndKind = "tak-diketahui"
)

// edit menulis ulang bubble progres. Gagal edit (mis. pesan terlalu lama
// melewati window edit WA ~15 menit) hanya dicatat ke console — progres
// tetap tercatat di sana, tidak menggagalkan panggilan.
func (p *callProgress) edit(ctx context.Context, text string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, err := p.client.SendMessage(ctx, p.chat, p.client.BuildEdit(p.chat, p.msgID, &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String(text)},
	}))
	if err != nil {
		logfmt.Warn("Gagal edit progres call ke %s: %v\n", p.phone, err)
	}
}

// onRinging dipanggil saat fase RINGING (HP target berdering).
func (p *callProgress) onRinging() {
	p.mu.Lock()
	ringing := p.acceptedAt.IsZero() && !p.ended
	p.mu.Unlock()
	if ringing {
		p.edit(context.Background(), "Berdering ke "+p.phone+"...")
	}
}

// onAccept dipanggil saat target MENGANGKAT: catat waktu, kabari, dan putar audio
// (audioSrc langsung atau aset suara #keyword bila ada).
func (p *callProgress) onAccept(call *meowcaller.Call) {
	p.mu.Lock()
	if p.ended {
		p.mu.Unlock()
		return
	}
	p.acceptedAt = time.Now()
	phone := p.phone
	keyword := p.audioKeyword
	src := p.audioSrc
	p.mu.Unlock()

	logfmt.Call("Panggilan ke %s diterima\n", phone)
	p.edit(context.Background(), "Terhubung dengan "+phone+"...")

	if src != nil {
		call.Play(src)
		return
	}
	if keyword != "" {
		if assetSrc, err := openVoiceAsset(keyword); err != nil {
			logfmt.Warn("Gagal buka aset suara #%s: %v\n", keyword, err)
		} else {
			call.Play(assetSrc)
			return
		}
	}
}

// onEnd dipanggil saat panggilan BERAKHIR dalam kondisi apapun. Kalau sempat
// terhubung, laporkan durasinya; kalau tidak, klasifikasikan alasannya
// (ditolak / tidak dijawab / lainnya) dari reason string server.
func (p *callProgress) onEnd(reason string) {
	p.mu.Lock()
	if p.ended {
		p.mu.Unlock()
		return
	}
	p.ended = true
	acceptedAt := p.acceptedAt
	phone := p.phone
	kind := p.endKind
	audioPath := p.audioPath
	audioSrc := p.audioSrc
	p.audioPath = ""
	p.audioSrc = nil
	p.mu.Unlock()

	if audioSrc != nil {
		_ = audioSrc.Close()
	}
	if audioPath != "" {
		_ = os.Remove(audioPath)
	}

	logfmt.Call("Panggilan ke %s berakhir: %s\n", phone, reason)
	var text string
	if !acceptedAt.IsZero() {
		text = fmt.Sprintf("Panggilan dengan %s berakhir (durasi %s).", phone, timex.FormatDuration(time.Since(acceptedAt).Round(time.Second)))
		kind = CallEndAnswered
	} else {
		classified := classifyCallEnd(reason)
		text = fmt.Sprintf("Panggilan ke %s %s.", phone, classified)
		switch classified {
		case "ditolak":
			kind = CallEndRejected
		case "tidak dijawab":
			kind = CallEndMissed
		default:
			kind = CallEndUnknown
		}
	}
	p.mu.Lock()
	p.endKind = kind
	p.mu.Unlock()
	p.edit(context.Background(), text)
}

// classifyCallEnd memetakan reason string server jadi bahasa manusia.
// Reason adalah string protokol bebas (bisa beda tiap kasus), jadi dicocokkan
// longgar per kata kunci — yang tidak dikenali dilaporkan apa adanya supaya
// tetap informatif dan gampang dipetakan belakangan.
func classifyCallEnd(reason string) string {
	r := strings.ToLower(strings.TrimSpace(reason))
	switch {
	case r == "":
		return "berakhir sebelum terhubung"
	case strings.Contains(r, "reject") || strings.Contains(r, "declin") || strings.Contains(r, "busy"):
		return "ditolak"
	case strings.Contains(r, "timeout") || strings.Contains(r, "no-answer") || strings.Contains(r, "noanswer") ||
		strings.Contains(r, "missed") || strings.Contains(r, "unavail") || strings.Contains(r, "not-answered"):
		return "tidak dijawab"
	default:
		return fmt.Sprintf("berakhir sebelum terhubung (alasan: %s)", reason)
	}
}

// CallWithProgress melakukan panggilan WhatsApp keluar ke nomor HP target
// dan melaporkan SELURUH progresnya (memanggil → berdering → terhubung →
// berakhir + durasi / ditolak / tidak dijawab) dalam SATU bubble di chat
// yang diedit tiap status berubah. Dipakai command .voicecall, jadwal tersimpan,
// DAN tool AI make_call — satu implementasi, tiga pintu masuk (aset suara
// kosong).
func CallWithProgress(ctx context.Context, client *whatsmeow.Client, chat types.JID, target string) error {
	return CallWithProgressAsset(ctx, client, chat, target, "")
}

// CallWithProgressAsset sama seperti CallWithProgress tapi dengan aset suara
// opsional (#keyword) yang diputar saat target mengangkat.
func CallWithProgressAsset(ctx context.Context, client *whatsmeow.Client, chat types.JID, target, keyword string) error {
	return CallWithProgressCustom(ctx, client, chat, target, keyword, nil, "")
}

// CallWithProgressCustom melakukan panggilan WhatsApp keluar dengan progres satu bubble,
// mendukung keyword aset suara ATAU AudioSource langsung (misal dari reply audio).
func CallWithProgressCustom(ctx context.Context, client *whatsmeow.Client, chat types.JID, target, keyword string, audioSrc meowcaller.AudioSource, audioPath string) error {
	if callClient == nil {
		if audioSrc != nil {
			_ = audioSrc.Close()
		}
		if audioPath != "" {
			_ = os.Remove(audioPath)
		}
		return fmt.Errorf("fitur call belum aktif")
	}
	// Audit telepon-diri: menolak menelepon nomor bot sendiri (sia-sia).
	if IsBotPhoneTarget(client, target) {
		if audioSrc != nil {
			_ = audioSrc.Close()
		}
		if audioPath != "" {
			_ = os.Remove(audioPath)
		}
		return fmt.Errorf("nomor %s adalah nomor bot sendiri", target)
	}
	resp, err := client.SendMessage(ctx, chat, &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("Memanggil " + target + "...")},
	})
	if err != nil {
		if audioSrc != nil {
			_ = audioSrc.Close()
		}
		if audioPath != "" {
			_ = os.Remove(audioPath)
		}
		return fmt.Errorf("gagal kirim bubble progres: %w", err)
	}
	p := &callProgress{
		client:       client,
		chat:         chat,
		msgID:        resp.ID,
		phone:        target,
		audioKeyword: keyword,
		audioSrc:     audioSrc,
		audioPath:    audioPath,
	}

	call, err := callClient.Call(ctx, target)
	if err != nil {
		if audioSrc != nil {
			_ = audioSrc.Close()
		}
		if audioPath != "" {
			_ = os.Remove(audioPath)
		}
		p.edit(ctx, "Gagal memanggil "+target+": "+err.Error())
		return nil // sudah dijelaskan di bubble, jangan error ganda
	}

	call.OnStateChange(func(ph meowcaller.CallPhase) {
		if ph == meowcaller.CallPhaseRinging {
			p.onRinging()
		}
	})
	call.OnPeerAccept(func() { p.onAccept(call) })
	call.OnEnd(func(reason string) { p.onEnd(reason) })
	return nil
}

// CallAndWait melakukan panggilan WhatsApp keluar lalu MENUNGGU sampai
// berakhir, dan melaporkan apakah target MENGANGKAT (answered=true) serta
// klasifikasi akhirnya (endKind: diangkat/ditolak/tak-terjawab/
// tak-diketahui). Dipakai loop eskalasi reminder yang butuh keputusan
// lanjut-vs-berhenti berdasarkan jawaban — beda dari CallWithProgress yang
// kembali seketika setelah panggilan ditempatkan (tanpa tahu hasilnya).
//
// Bubble progres SAMA persis (berdering/terhubung/berakhir) supaya UX
// konsisten. Error hanya untuk kegagalan fatal (fitur mati, bubble tak
// terkirim, context dibatalkan, telepon-diri, timeout); kegagalan
// menempatkan panggilan dilaporkan lewat bubble + return (false,
// CallEndUnknown, nil) agar pemanggil berhenti dengan pesan, bukan retry
// buta.
// callWaitTimeout adalah batas maksimum menunggu status akhir panggilan di
// CallAndWait. Normalnya panggilan selesai (diangkat/ditolak/tak terjawab)
// dalam 1–2 menit; 3 menit memberi ruang untuk nada sambung panjang tanpa
// membiarkan goroutine + lock eskalasi owner macet selamanya.
const callWaitTimeout = 3 * time.Minute

func CallAndWait(ctx context.Context, client *whatsmeow.Client, chat types.JID, target string) (bool, CallEndKind, error) {
	if callClient == nil {
		return false, CallEndUnknown, fmt.Errorf("fitur call belum aktif")
	}
	// Audit telepon-diri: jaring pengaman terakhir (lapis 1 ada di
	// CallWithProgress/ScheduleCall).
	if IsBotPhoneTarget(client, target) {
		return false, CallEndUnknown, fmt.Errorf("tidak bisa menelepon nomor bot sendiri")
	}
	resp, err := client.SendMessage(ctx, chat, &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("Memanggil " + target + "...")},
	})
	if err != nil {
		return false, CallEndUnknown, fmt.Errorf("gagal kirim bubble progres: %w", err)
	}
	p := &callProgress{client: client, chat: chat, msgID: resp.ID, phone: target}
	done := make(chan struct{}, 1)

	call, err := callClient.Call(ctx, target)
	if err != nil {
		p.edit(ctx, "Gagal memanggil "+target+": "+err.Error())
		return false, CallEndUnknown, nil
	}

	call.OnStateChange(func(ph meowcaller.CallPhase) {
		if ph == meowcaller.CallPhaseRinging {
			p.onRinging()
		}
	})
	call.OnPeerAccept(func() { p.onAccept(call) })
	call.OnEnd(func(reason string) {
		p.onEnd(reason)
		select {
		case done <- struct{}{}:
		default:
		}
	})

	select {
	case <-done:
	case <-ctx.Done():
		return false, CallEndUnknown, ctx.Err()
	case <-time.After(callWaitTimeout):
		// Jaring pengaman audit T1: kalau OnEnd tidak pernah fire (bug
		// lib/jaringan gantung), jangan tunggu selamanya sambil memegang
		// lock eskalasi owner — nyatakan gagal supaya lock lepas dan DM
		// "Gagal menelepon" terkirim oleh pemanggil.
		p.edit(ctx, "Panggilan ke "+target+" tidak mendapat respons (timeout).")
		return false, CallEndMissed, fmt.Errorf("panggilan timeout setelah %s tanpa status akhir", callWaitTimeout)
	}
	// acceptedAt/endKind hanya ditulis onAccept/onEnd (dijaga ended+mutex
	// di dalamnya); setelah sinyal done, nilainya final dan aman dibaca.
	p.mu.Lock()
	answered := !p.acceptedAt.IsZero()
	kind := p.endKind
	p.mu.Unlock()
	if answered {
		kind = CallEndAnswered
	} else if kind == "" {
		kind = CallEndUnknown
	}
	return answered, kind, nil
}

// doCall adalah pembungkus CallWithProgress untuk command .voicecall.
// Mendukung pemutaran audio dari keyword aset ATAU langsung dari media yang dilampirkan/direply.
func doCall(ctx context.Context, mctx *store.MessageContext, target, keyword string) error {
	var audioSrc meowcaller.AudioSource
	var audioPath string

	if keyword == "" {
		media, mime, err := takeRepliedMediaBytes(ctx, mctx, true)
		if err != nil {
			return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal unduh media: %v", err))
		}
		if len(media) > 0 {
			_ = mime
			if len(media) > videoMaxSourceBytes {
				return store.ReplyText(ctx, mctx, fmt.Sprintf("Media %.0f MB melebihi batas 100 MB.", float64(len(media))/(1<<20)))
			}
			wavTmp, err := extractCallAudio(ctx, media)
			if err != nil {
				return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal ekstrak audio: %v", err))
			}
			if wavTmp != "" {
				audioPath = wavTmp
				src, err := newLoopAudioSource(audioPath)
				if err != nil {
					logfmt.Warn("Gagal buka audio call %s: %v\n", audioPath, err)
					_ = os.Remove(audioPath)
					audioPath = ""
				} else {
					audioSrc = src
				}
			}
		}
	}

	return CallWithProgressCustom(ctx, mctx.Client, mctx.Chat, target, keyword, audioSrc, audioPath)
}

// handleCallList menangani ".voicecall jadwal": semua jadwal pending di semua
// chat, terurut waktu terdekat, masing-masing dengan ID untuk .voicecall cancel.
func handleCallList(ctx context.Context, mctx *store.MessageContext) error {
	pending, err := store.Groups().ListPendingCalls(ctx)
	if err != nil {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal baca jadwal: %v", err))
	}
	if len(pending) == 0 {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Tidak ada jadwal panggilan. Buat via `.voicecall <target>|<jam>` (%s).", timex.Name()))
	}
	var sb strings.Builder
	sb.WriteString("Jadwal panggilan:\n")
	for _, c := range pending {
		at := time.Unix(c.ScheduledAt, 0).In(timex.Zone())
		left := time.Until(time.Unix(c.ScheduledAt, 0)).Round(time.Minute)
		if left < 0 {
			left = 0
		}
		chat := c.ChatJID
		if i := strings.Index(chat, "@"); i >= 0 {
			chat = chat[:i]
		}
		fmt.Fprintf(&sb, "#%d: %s @ %s (%s lagi) [%s]\n",
			c.ID, c.TargetPhone, at.Format("02 Jan 15:04"), left, chat)
	}
	sb.WriteString("Batalkan via `.voicecall cancel <id>`.")
	return store.ReplyText(ctx, mctx, sb.String())
}

// handleCallCancel menangani ".voicecall cancel <id>": jadwal pending jadi
// cancelled — timer yang sudah terpasang tidak akan menelpon karena
// armScheduledCall mengecek status saat menyala.
func handleCallCancel(ctx context.Context, mctx *store.MessageContext) error {
	if len(mctx.Args) < 2 {
		return store.ReplyText(ctx, mctx, "Sertakan ID jadwal. Contoh: .voicecall cancel 3 (lihat ID via `.voicecall jadwal`).")
	}
	id, err := strconv.ParseInt(strings.TrimSpace(mctx.Args[1]), 10, 64)
	if err != nil || id <= 0 {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("ID tidak valid: %q. Lihat ID via `.voicecall jadwal`.", mctx.Args[1]))
	}
	removed, err := store.Groups().CancelScheduledCall(ctx, id)
	if err != nil {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Gagal membatalkan: %v", err))
	}
	if !removed {
		return store.ReplyText(ctx, mctx, fmt.Sprintf("Jadwal #%d tidak ditemukan (mungkin sudah jalan/lewat/batal).", id))
	}
	return store.ReplyText(ctx, mctx, fmt.Sprintf("Jadwal #%d dibatalkan.", id))
}

// ScheduleCall menyimpan jadwal panggilan ke SQLite (TAHAN RESTART) lalu
// memasang timer-nya. Mengembalikan ID jadwal. Saat waktunya tiba,
// panggilan dijalankan dengan CallWithProgress di chat yang sama.
// Menolak jadwal ke nomor bot sendiri (audit telepon-diri).
func ScheduleCall(chat types.JID, phone string, at time.Time) (int64, error) {
	if waClientForCalls != nil && IsBotPhoneTarget(waClientForCalls, phone) {
		return 0, fmt.Errorf("nomor %s adalah nomor bot sendiri", phone)
	}
	ctx := context.Background()
	id, err := store.Groups().AddScheduledCall(ctx, phone, chat.String(), at.Unix())
	if err != nil {
		return 0, err
	}
	armScheduledCall(id, chat, phone, time.Until(at))
	return id, nil
}

// armScheduledCall memasang timer in-memory untuk satu jadwal. Saat timer
// menyala, status dibaca ULANG dari DB — jadwal yang keburu di-cancel
// (.voicecall cancel) dilewati diam-diam (timer tak bisa ditarik mundur, tapi
// panggilan tidak jalan). Status ditulis "done" SEBELUM eksekusi (lihat
// MarkCallStatus) supaya jadwal yang sama tidak pernah jalan dobel.
func armScheduledCall(id int64, chat types.JID, phone string, delay time.Duration) {
	if delay < 0 {
		delay = 0
	}
	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		<-timer.C
		ctx := context.Background()
		if status, err := store.Groups().CallStatus(ctx, id); err != nil || status != store.ScheduledCallPending {
			return
		}
		_ = store.Groups().MarkCallStatus(ctx, id, store.ScheduledCallDone)
		if waClientForCalls == nil || callClient == nil {
			logfmt.Warn("Jadwal call #%d ke %s dilewati: fitur call belum aktif.\n", id, phone)
			return
		}
		if err := CallWithProgress(ctx, waClientForCalls, chat, phone); err != nil {
			logfmt.Warn("Jadwal call #%d ke %s gagal start: %v\n", id, phone, err)
		}
		// Eksekusi selesai (sukses/gagal — status sudah done): sapu baris
		// selesai >24 jam supaya tidak menunggu restart berikutnya.
		if n, perr := store.Groups().PruneOldCalls(ctx); perr != nil {
			logfmt.Warn("Gagal prune jadwal call lama: %v\n", perr)
		} else if n > 0 {
			logfmt.Clean("%d jadwal call lama dibersihkan.\n", n)
		}
	}()
}

// RestoreScheduledCalls dibaca sekali saat startup (main.go, setelah
// connect): semua jadwal pending dipasang ulang timernya. Jadwal yang
// waktunya sudah lewat selama bot mati ditandai "missed" + diberitahu ke
// chat-nya (TIDAK langsung ditelpon — menelpon diam-diam di jam yang salah
// lebih buruk daripada memberi tahu).
func RestoreScheduledCalls() {
	if waClientForCalls == nil {
		return
	}
	ctx := context.Background()
	pending, err := store.Groups().ListPendingCalls(ctx)
	if err != nil {
		logfmt.Warn("Gagal baca jadwal call tersimpan: %v\n", err)
		return
	}
	now := time.Now()
	// Bersihkan baris selesai >24 jam (keputusan owner: tanpa riwayat).
	if n, perr := store.Groups().PruneOldCalls(ctx); perr != nil {
		logfmt.Warn("Gagal prune jadwal call lama: %v\n", perr)
	} else if n > 0 {
		logfmt.Clean("%d jadwal call lama dibersihkan.\n", n)
	}
	for _, c := range pending {
		chat, err := types.ParseJID(c.ChatJID)
		if err != nil {
			logfmt.Warn("Jadwal call #%d JID rusak (%s), ditandai missed.\n", c.ID, c.ChatJID)
			_ = store.Groups().MarkCallStatus(ctx, c.ID, store.ScheduledCallMissed)
			continue
		}
		at := time.Unix(c.ScheduledAt, 0)
		if !at.After(now) {
			_ = store.Groups().MarkCallStatus(ctx, c.ID, store.ScheduledCallMissed)
			_, _ = waClientForCalls.SendMessage(ctx, chat, &waE2E.Message{
				ExtendedTextMessage: &waE2E.ExtendedTextMessage{
					Text: proto.String(fmt.Sprintf("Jadwal panggilan ke %s (pukul %s %s) terlewat karena bot mati. Buat ulang kalau masih perlu.", c.TargetPhone, at.In(timex.Zone()).Format("15:04"), timex.Name())),
				},
			})
			continue
		}
		armScheduledCall(c.ID, chat, c.TargetPhone, time.Until(at))
	}
	if len(pending) > 0 {
		logfmt.Plain("%d jadwal panggilan dipulihkan.\n", len(pending))
	}
}
