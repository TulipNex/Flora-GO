// flora-bridge adalah helper jembatan Flora↔Florian yang dipanggil Flora
// lewat SSH di VPS. Baca arsip pesan (read-only) + enqueue job kirim +
// cek status job. Semua output JSON ke stdout; error ke stderr, exit != 0.
//
// Pemakaian (dari /root/Flora-Go):
//
//	./flora-bridge list-chats
//	./flora-bridge read <chat-jid> [--limit N] [--since <epoch>]
//	./flora-bridge search <kata...> [--chat <chat-jid>] [--limit N]
//	./flora-bridge enqueue '<json payload>'   (atau: echo '<json>' | ./flora-bridge enqueue -)
//	./flora-bridge job-status <id>
//	./flora-bridge jobs [--limit N]
//
// Database default data/florian.db (relatif cwd); override --db <path>
// atau env FLORIAN_DB. Contoh payload enqueue:
//
//	{"chat":"120363...@g.us","type":"text","text":"halo grup"}
//	{"chat":"628...@s.whatsapp.net","type":"media","media_kind":"image","path":"/root/Flora-files/bridge-uploads/foto.jpg","caption":"nih"}
//	{"chat":"120363...@g.us","type":"poll","question":"Makan apa?","options":["Nasi","Mie"]}
//	{"chat":"628...@s.whatsapp.net","type":"live_location","latitude":-6.1754,"longitude":106.8272,"caption":"di sini"}
//	  live_location = sesi: default 15 menit, update tiap 30 detik.
//	  Atur dengan "duration_minutes" (maks 480) + "update_interval_seconds" (10..300).
//
// PENTING: enqueue = pesan BENAR-BENAR terkirim sebagai Florian dalam
// hitungan detik. Flora wajib konfirmasi Mitra dulu (aturan perilaku).
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/polymorfa/hypermeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite"

	"wabot-go/internal/bridgejob"
	"wabot-go/internal/store"
)

var dbPath string

func main() {
	fs := flag.NewFlagSet("flora-bridge", flag.ContinueOnError)
	fs.StringVar(&dbPath, "db", "", "path florian.db (default: env FLORIAN_DB atau data/florian.db)")
	fs.SetOutput(io.Discard)
	// Flag --db boleh sebelum subcommand; sisanya diteruskan.
	args := os.Args[1:]
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		if err := fs.Parse(args[:1]); err != nil {
			// --db <path> butuh dua argumen.
			if len(args) >= 2 {
				if err := fs.Parse(args[:2]); err == nil {
					args = args[2:]
					continue
				}
			}
			fatal("flag tidak dikenal: %s", args[0])
		}
		args = args[1:]
	}
	if dbPath == "" {
		dbPath = os.Getenv("FLORIAN_DB")
	}
	if dbPath == "" {
		dbPath = "data/florian.db"
	}
	if len(args) == 0 {
		usage()
	}
	var err error
	switch args[0] {
	case "list-chats":
		err = cmdListChats()
	case "read":
		err = cmdRead(args[1:])
	case "search":
		err = cmdSearch(args[1:])
	case "enqueue":
		err = cmdEnqueue(args[1:])
	case "job-status":
		err = cmdJobStatus(args[1:])
	case "jobs":
		err = cmdJobs(args[1:])
	default:
		usage()
	}
	if err != nil {
		fatal("%v", err)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "pakai: flora-bridge [--db path] list-chats | read <chat> [--limit N] [--since epoch] | search <kata> [--chat chat] [--limit N] | enqueue <json|-> | job-status <id> | jobs [--limit N]")
	os.Exit(2)
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "flora-bridge: "+format+"\n", args...)
	os.Exit(1)
}

func emit(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// openRO membuka DB read-only untuk perintah baca. mode=ro + busy_timeout;
// WAL membuat pembaca tidak memblokir bot.
func openRO() (*sql.DB, error) {
	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(10000)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		return nil, fmt.Errorf("gagal membuka %s: %w", dbPath, err)
	}
	return db, nil
}

// --- resolusi nama ---

type nameResolver struct {
	byLID   map[string]string // lid user -> nama
	byPN    map[string]string // nomor -> nama
	ownerPN map[string]bool   // lid user -> owner
	groups  map[string]string // chat_jid -> nama grup
}

func loadNames(db *sql.DB) *nameResolver {
	nr := &nameResolver{
		byLID: map[string]string{}, byPN: map[string]string{},
		ownerPN: map[string]bool{}, groups: map[string]string{},
	}
	// Semua tabel opsional: DB segar mungkin belum punya semuanya.
	if rows, err := db.Query(`SELECT COALESCE(lid,''), COALESCE(pn,''), COALESCE(pushname,''), COALESCE(full_name,'') FROM users`); err == nil {
		defer rows.Close()
		for rows.Next() {
			var lid, pn, push, full string
			if rows.Scan(&lid, &pn, &push, &full) != nil {
				continue
			}
			name := push
			if name == "" {
				name = full
			}
			if name == "" {
				continue
			}
			if lid != "" {
				nr.byLID[lid] = name
			}
			if pn != "" {
				nr.byPN[pn] = name
			}
		}
	}
	if rows, err := db.Query(`SELECT lid, phone FROM owner_lids`); err == nil {
		defer rows.Close()
		for rows.Next() {
			var lid, phone string
			if rows.Scan(&lid, &phone) == nil {
				nr.ownerPN[lid] = true
				if _, ok := nr.byLID[lid]; !ok {
					nr.byLID[lid] = phone
				}
			}
		}
	}
	if rows, err := db.Query(`SELECT chat_jid, name FROM group_ids`); err == nil {
		defer rows.Close()
		for rows.Next() {
			var jid, name string
			if rows.Scan(&jid, &name) == nil && name != "" {
				nr.groups[jid] = name
			}
		}
	}
	return nr
}

// senderName: nama terbaik untuk kolom sender arsip ("bot", JID, atau LID).
func (nr *nameResolver) senderName(sender string) string {
	if sender == "bot" {
		return "Florian"
	}
	user := sender
	if at := strings.LastIndex(sender, "@"); at > 0 {
		user = sender[:at]
	}
	if nr.ownerPN[user] {
		return "Mitra (owner)"
	}
	if name, ok := nr.byLID[user]; ok {
		return name
	}
	if name, ok := nr.byPN[user]; ok {
		return name
	}
	return user
}

// --- parse pesan arsip ---

type outMessage struct {
	Rowid  int64  `json:"rowid"`
	ID     string `json:"id"`
	Chat   string `json:"chat"`
	Sender string `json:"sender"`
	Name   string `json:"name"`
	TS     int64  `json:"ts"`
	Time   string `json:"time"` // WITA, untuk dibaca manusia
	Type   string `json:"type"`
	Text   string `json:"text"`
}

var wita = time.FixedZone("WITA", 8*3600)

func parseRow(nr *nameResolver, rowid int64, id, chat, sender string, ts int64, data []byte) outMessage {
	om := outMessage{
		Rowid: rowid, ID: id, Chat: chat, Sender: sender,
		Name: nr.senderName(sender), TS: ts,
		Time: time.Unix(ts, 0).In(wita).Format("2006-01-02 15:04:05"),
	}
	var msg waE2E.Message
	if err := proto.Unmarshal(data, &msg); err != nil {
		om.Type = "rusak"
		om.Text = "(gagal decode protobuf)"
		return om
	}
	m := store.UnwrapMessage(&msg)
	if m == nil {
		om.Type = "kosong"
		return om
	}
	tipe, ringkasan := store.DescribeMessage(m)
	om.Type = tipe
	om.Text = messageBody(m, ringkasan)
	return om
}

// messageBody mengambil isi terbaca: teks penuh / caption penuh, bukan
// ringkasan satu baris DescribeMessage.
func messageBody(m *waE2E.Message, fallback string) string {
	switch {
	case m.GetConversation() != "":
		return m.GetConversation()
	case m.GetExtendedTextMessage() != nil:
		return m.GetExtendedTextMessage().GetText()
	case m.GetImageMessage() != nil:
		return captionOr(m.GetImageMessage().GetCaption(), fallback)
	case m.GetVideoMessage() != nil:
		return captionOr(m.GetVideoMessage().GetCaption(), fallback)
	case m.GetDocumentMessage() != nil:
		doc := m.GetDocumentMessage()
		if c := doc.GetCaption(); c != "" {
			return c
		}
		return fallback
	case m.GetPollCreationMessage() != nil:
		poll := m.GetPollCreationMessage()
		var opts []string
		for _, o := range poll.GetOptions() {
			opts = append(opts, o.GetOptionName())
		}
		return poll.GetName() + " [" + strings.Join(opts, " | ") + "]"
	case m.GetInteractiveMessage() != nil:
		im := m.GetInteractiveMessage()
		parts := []string{im.GetHeader().GetTitle(), im.GetBody().GetText(), im.GetFooter().GetText()}
		return strings.TrimSpace(strings.Join(nonEmpty(parts), "\n"))
	case m.GetButtonsMessage() != nil:
		return m.GetButtonsMessage().GetContentText()
	case m.GetListMessage() != nil:
		lm := m.GetListMessage()
		return strings.TrimSpace(lm.GetTitle() + "\n" + lm.GetDescription())
	case m.GetTemplateMessage() != nil:
		if hyd := m.GetTemplateMessage().GetHydratedTemplate(); hyd != nil {
			return hyd.GetHydratedContentText()
		}
	}
	if fallback == "-" {
		return ""
	}
	return fallback
}

func captionOr(caption, fallback string) string {
	if caption != "" {
		return caption
	}
	if fallback == "-" {
		return ""
	}
	return fallback
}

func nonEmpty(in []string) []string {
	var out []string
	for _, s := range in {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

// --- subcommands baca ---

func cmdListChats() error {
	db, err := openRO()
	if err != nil {
		return err
	}
	defer db.Close()
	nr := loadNames(db)
	rows, err := db.Query(`SELECT chat, COUNT(*), MAX(ts) FROM crm_messages GROUP BY chat ORDER BY MAX(ts) DESC`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type chatInfo struct {
		Chat     string `json:"chat"`
		Name     string `json:"name,omitempty"`
		Kind     string `json:"kind"`
		Messages int64  `json:"messages"`
		LastTS   int64  `json:"last_ts"`
		LastTime string `json:"last_time"`
	}
	out := []chatInfo{}
	for rows.Next() {
		var ci chatInfo
		if err := rows.Scan(&ci.Chat, &ci.Messages, &ci.LastTS); err != nil {
			return err
		}
		ci.Kind = "dm"
		if strings.HasSuffix(ci.Chat, "@g.us") {
			ci.Kind = "group"
			ci.Name = nr.groups[ci.Chat]
		} else {
			ci.Name = nr.senderName(ci.Chat)
		}
		ci.LastTime = time.Unix(ci.LastTS, 0).In(wita).Format("2006-01-02 15:04:05")
		out = append(out, ci)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	emit(map[string]any{"chats": out})
	return nil
}

func parseLimitSince(args []string) (rest []string, limit int, since int64, chat string, err error) {
	limit = 50
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--limit":
			if i+1 >= len(args) {
				return nil, 0, 0, "", fmt.Errorf("--limit butuh angka")
			}
			limit, err = strconv.Atoi(args[i+1])
			if err != nil {
				return nil, 0, 0, "", fmt.Errorf("--limit tidak valid: %s", args[i+1])
			}
			i++
		case "--since":
			if i+1 >= len(args) {
				return nil, 0, 0, "", fmt.Errorf("--since butuh epoch")
			}
			since, err = strconv.ParseInt(args[i+1], 10, 64)
			if err != nil {
				return nil, 0, 0, "", fmt.Errorf("--since tidak valid: %s", args[i+1])
			}
			i++
		case "--chat":
			if i+1 >= len(args) {
				return nil, 0, 0, "", fmt.Errorf("--chat butuh JID")
			}
			chat = args[i+1]
			i++
		default:
			rest = append(rest, args[i])
		}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 1000 {
		limit = 1000
	}
	return rest, limit, since, chat, nil
}

func queryMessages(db *sql.DB, nr *nameResolver, where string, args []any, limit int) ([]outMessage, error) {
	rows, err := db.Query(`SELECT rowid, id, chat, sender, ts, data FROM crm_messages `+
		where+` ORDER BY rowid DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []outMessage
	for rows.Next() {
		var rowid, ts int64
		var id, chat, sender string
		var data []byte
		if err := rows.Scan(&rowid, &id, &chat, &sender, &ts, &data); err != nil {
			return nil, err
		}
		out = append(out, parseRow(nr, rowid, id, chat, sender, ts, data))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Kronologis: tertua dulu, enak dibaca sebagai percakapan.
	sort.Slice(out, func(i, j int) bool { return out[i].Rowid < out[j].Rowid })
	if out == nil {
		out = []outMessage{}
	}
	return out, nil
}

func cmdRead(args []string) error {
	rest, limit, since, _, err := parseLimitSince(args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return fmt.Errorf("pakai: read <chat-jid> [--limit N] [--since epoch]")
	}
	chat := rest[0]
	db, err := openRO()
	if err != nil {
		return err
	}
	defer db.Close()
	nr := loadNames(db)
	where := `WHERE chat = ?`
	qargs := []any{chat}
	if since > 0 {
		where += ` AND ts >= ?`
		qargs = append(qargs, since)
	}
	msgs, err := queryMessages(db, nr, where, qargs, limit)
	if err != nil {
		return err
	}
	emit(map[string]any{"chat": chat, "name": nr.groups[chat], "count": len(msgs), "messages": msgs})
	return nil
}

func cmdSearch(args []string) error {
	rest, limit, _, chat, err := parseLimitSince(args)
	if err != nil {
		return err
	}
	query := strings.TrimSpace(strings.Join(rest, " "))
	if query == "" {
		return fmt.Errorf("pakai: search <kata> [--chat chat-jid] [--limit N]")
	}
	db, err := openRO()
	if err != nil {
		return err
	}
	defer db.Close()
	nr := loadNames(db)
	// Pindai 20000 pesan terbaru; arsip maks ~1000/chat jadi ini longgar.
	where := ``
	var qargs []any
	if chat != "" {
		where = `WHERE chat = ?`
		qargs = append(qargs, chat)
	}
	msgs, err := queryMessages(db, nr, where, qargs, 20000)
	if err != nil {
		return err
	}
	needle := strings.ToLower(query)
	var hits []outMessage
	for _, m := range msgs {
		if strings.Contains(strings.ToLower(m.Text), needle) {
			hits = append(hits, m)
		}
	}
	if len(hits) > limit {
		hits = hits[len(hits)-limit:]
	}
	if hits == nil {
		hits = []outMessage{}
	}
	emit(map[string]any{"query": query, "count": len(hits), "messages": hits})
	return nil
}

// --- subcommands job ---

func openBridge() (*store.BridgeDB, error) {
	if err := store.OpenBridgeDB(dbPath); err != nil {
		return nil, err
	}
	return store.Bridge(), nil
}

func cmdEnqueue(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("pakai: enqueue '<json payload>' atau enqueue - (JSON dari stdin)")
	}
	raw := []byte(args[0])
	if args[0] == "-" {
		var err error
		raw, err = io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
	}
	p, err := bridgejob.Parse(raw)
	if err != nil {
		return err
	}
	db, err := openBridge()
	if err != nil {
		return err
	}
	id, err := db.EnqueueBridgeJob(context.Background(), p.Chat, p.Type, string(raw))
	if err != nil {
		return err
	}
	emit(map[string]any{"job_id": id, "status": store.BridgePending, "chat": p.Chat, "type": p.Type})
	return nil
}

func cmdJobStatus(args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("pakai: job-status <id>")
	}
	id, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil {
		return fmt.Errorf("id tidak valid: %s", args[0])
	}
	db, err := openBridge()
	if err != nil {
		return err
	}
	job, err := db.BridgeJobByID(context.Background(), id)
	if err != nil {
		return err
	}
	emit(job)
	return nil
}

func cmdJobs(args []string) error {
	_, limit, _, _, err := parseLimitSince(args)
	if err != nil {
		return err
	}
	db, err := openBridge()
	if err != nil {
		return err
	}
	jobs, err := db.ListBridgeJobs(context.Background(), limit)
	if err != nil {
		return err
	}
	if jobs == nil {
		jobs = []store.BridgeJob{}
	}
	emit(map[string]any{"jobs": jobs})
	return nil
}
