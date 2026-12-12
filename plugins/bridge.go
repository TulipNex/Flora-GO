package plugins

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/proto/waCommon"
	"github.com/polymorfa/hypermeow/proto/waE2E"
	"github.com/polymorfa/hypermeow/types"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"wabot-go/internal/bridgejob"
	"wabot-go/internal/logfmt"
	"wabot-go/internal/messaging"
	"wabot-go/internal/store"
)

// Jembatan Flora↔Florian: poller antrean bridge_jobs. Flora menulis job
// lewat helper cmd/flora-bridge (SSH), poller ini mengeksekusi kiriman
// sebagai Florian dan menulis balik statusnya. Aturan "Flora selalu tanya
// Mitra dulu sebelum kirim" adalah aturan perilaku Flora, bukan di sini;
// pengaman teknis di sini: validasi payload ulang + rate limit.
//
// Kiriman bridge SENGAJA langsung client.SendMessage (bukan
// store.SendMessage): mode hide/SPR tidak boleh mengalihkan kiriman yang
// memang diminta tampil publik sebagai Florian.

const (
	bridgePollInterval = 2 * time.Second
	bridgeRatePerMin   = 10
	bridgeSendTimeout  = 2 * time.Minute
	bridgeMediaMaxSize = 128 << 20 // 128 MiB, jaga RAM VPS 2 GB
	bridgeUploadDir    = "/root/Flora-files/bridge-uploads"

	// Sesi live location: update berkala TIDAK dihitung ke rate limit
	// job (10/menit) karena bukan job baru — tapi jumlah sesi bersamaan
	// dibatasi supaya update tidak membanjiri koneksi.
	bridgeLiveMaxSessions = 5
	bridgeLiveMaxFailures = 3 // gagal beruntun sebanyak ini = sesi berhenti
)

// Sesi live location aktif, kunci = JID chat. Sesi baru ke chat yang sama
// membatalkan sesi lama (klien hanya menampilkan satu live location).
// Restart bot mengakhiri semua sesi (goroutine mati) — penerima melihatnya
// kedaluwarsa, sama seperti pengirim menutup aplikasi.
type bridgeLiveSession struct {
	jobID  int64
	cancel context.CancelFunc
}

var (
	bridgeLiveMu       sync.Mutex
	bridgeLiveSessions = map[string]bridgeLiveSession{}
)

var (
	bridgeClient *whatsmeow.Client
	bridgeOnce   sync.Once
)

// InitBridge memasang client + menyalakan poller antrean bridge sekali.
func InitBridge(client *whatsmeow.Client) {
	bridgeClient = client
	bridgeOnce.Do(func() {
		go bridgePollLoop()
	})
}

func bridgePollLoop() {
	ticker := time.NewTicker(bridgePollInterval)
	defer ticker.Stop()
	for range ticker.C {
		bridgeTick()
	}
}

// bridgeTick mengeksekusi maksimal satu job per tick (serial, urut).
func bridgeTick() {
	client := bridgeClient
	db := store.Bridge()
	if client == nil || db == nil || !client.IsConnected() {
		return
	}
	ctx := context.Background()
	if db.RecentBridgeSends(ctx, time.Now().Add(-time.Minute).Unix()) >= bridgeRatePerMin {
		return // rate limit: job tetap pending, tick berikutnya coba lagi
	}
	job, err := db.ClaimNextBridgeJob(ctx)
	if err != nil {
		logfmt.Warn("bridge: gagal ambil job: %v\n", err)
		return
	}
	if job == nil {
		return
	}
	msgID, label, err := executeBridgeJob(ctx, client, job)
	if err != nil {
		logfmt.Warn("bridge: job %d (%s ke %s) gagal: %v\n", job.ID, job.Type, job.Chat, err)
		_ = db.FinishBridgeJob(ctx, job.ID, store.BridgeFailed, "", err.Error())
		return
	}
	_ = db.FinishBridgeJob(ctx, job.ID, store.BridgeSent, msgID, "")
	logfmt.Info("bridge: job %d (%s) terkirim ke %s sebagai %s\n", job.ID, job.Type, job.Chat, label)
}

// executeBridgeJob membangun + mengirim pesan satu job. Mengembalikan
// message id dan label tipe untuk log.
func executeBridgeJob(ctx context.Context, client *whatsmeow.Client, job *store.BridgeJob) (string, string, error) {
	p, err := bridgejob.Parse([]byte(job.Payload))
	if err != nil {
		return "", "", err
	}
	if p.Chat != job.Chat || p.Type != job.Type {
		return "", "", fmt.Errorf("payload tidak cocok dengan kolom job (chat/type)")
	}
	chatJID, err := types.ParseJID(p.Chat)
	if err != nil {
		return "", "", fmt.Errorf("chat JID tidak valid: %v", err)
	}
	if p.Type == bridgejob.TypeLiveLocation {
		bridgeLiveMu.Lock()
		_, replacing := bridgeLiveSessions[p.Chat]
		active := len(bridgeLiveSessions)
		bridgeLiveMu.Unlock()
		if !replacing && active >= bridgeLiveMaxSessions {
			return "", "", fmt.Errorf("sesi live location aktif sudah %d (maks %d), tunggu salah satu selesai", active, bridgeLiveMaxSessions)
		}
	}
	sendCtx, cancel := context.WithTimeout(ctx, bridgeSendTimeout)
	defer cancel()

	msg, extra, label, err := buildBridgeMessage(sendCtx, client, p)
	if err != nil {
		return "", "", err
	}
	resp, err := client.SendMessage(sendCtx, chatJID, msg, extra...)
	if err != nil {
		return "", "", fmt.Errorf("gagal kirim: %w", err)
	}
	// Bookkeeping sama seperti kiriman command: log, tracker, arsip keluar.
	mctx := &store.MessageContext{Client: client, Chat: chatJID, Sender: chatJID}
	store.LogOutgoing(mctx, "bridge-"+p.Type, label)
	store.TrackBotMessageID(resp.ID, "bridge: "+label)
	store.ArchiveOutgoingMessage(p.Chat, string(resp.ID), msg)
	if p.Type == bridgejob.TypeLiveLocation {
		// Job ditandai sent dari pesan AWAL; update sesi berjalan di
		// goroutine best-effort dan tidak mengubah status job.
		startBridgeLiveSession(client, chatJID, p, job.ID)
	}
	return string(resp.ID), label, nil
}

// buildLiveLocationMessage merakit satu pesan live location (awal/update).
// Sequence naik dan TimeOffset = detik sejak sesi mulai adalah penanda
// sesi hidup bagi klien penerima; tanpa update berkala live location
// langsung tampil kedaluwarsa.
func buildLiveLocationMessage(p *bridgejob.Payload, sequence int64, timeOffsetSeconds uint32) *waE2E.Message {
	accuracy := uint32(10)
	if p.Accuracy > 0 {
		accuracy = uint32(p.Accuracy + 0.5)
	}
	ll := &waE2E.LiveLocationMessage{
		DegreesLatitude:                   proto.Float64(p.Latitude),
		DegreesLongitude:                  proto.Float64(p.Longitude),
		AccuracyInMeters:                  proto.Uint32(accuracy),
		SpeedInMps:                        proto.Float32(float32(p.Speed)),
		DegreesClockwiseFromMagneticNorth: proto.Uint32(uint32(p.Degrees) % 360),
		SequenceNumber:                    proto.Int64(sequence),
		TimeOffset:                        proto.Uint32(timeOffsetSeconds),
	}
	if p.Caption != "" {
		ll.Caption = proto.String(p.Caption)
	}
	return &waE2E.Message{LiveLocationMessage: ll}
}

func bridgeLiveInitialSequence(p *bridgejob.Payload) int64 {
	if p.Sequence <= 0 {
		return 1
	}
	return p.Sequence
}

// startBridgeLiveSession menjalankan update berkala sampai durasi habis.
// Koordinat tetap (Flora tidak berpindah); yang berubah sequence +
// timeOffset. Gagal beruntun bridgeLiveMaxFailures kali menghentikan sesi.
func startBridgeLiveSession(client *whatsmeow.Client, chatJID types.JID, p *bridgejob.Payload, jobID int64) {
	duration := time.Duration(p.LiveDurationMinutes()) * time.Minute
	interval := time.Duration(p.LiveUpdateIntervalSeconds()) * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), duration)

	bridgeLiveMu.Lock()
	if old, ok := bridgeLiveSessions[p.Chat]; ok {
		old.cancel() // sesi lama ke chat sama digantikan
	}
	bridgeLiveSessions[p.Chat] = bridgeLiveSession{jobID: jobID, cancel: cancel}
	bridgeLiveMu.Unlock()

	logfmt.Info("bridge: sesi live location job %d ke %s mulai (%d menit, update tiap %d detik)\n",
		jobID, p.Chat, p.LiveDurationMinutes(), p.LiveUpdateIntervalSeconds())

	go func() {
		defer func() {
			bridgeLiveMu.Lock()
			if cur, ok := bridgeLiveSessions[p.Chat]; ok && cur.jobID == jobID {
				delete(bridgeLiveSessions, p.Chat)
			}
			bridgeLiveMu.Unlock()
			cancel()
		}()
		start := time.Now()
		sequence := bridgeLiveInitialSequence(p)
		failures := 0
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				logfmt.Info("bridge: sesi live location job %d ke %s selesai\n", jobID, p.Chat)
				return
			case <-ticker.C:
			}
			sequence++
			offset := uint32(time.Since(start).Seconds())
			sendCtx, sendCancel := context.WithTimeout(ctx, 30*time.Second)
			_, err := client.SendMessage(sendCtx, chatJID, buildLiveLocationMessage(p, sequence, offset))
			sendCancel()
			if err != nil {
				failures++
				logfmt.Warn("bridge: update live location job %d ke %s gagal (%d/%d): %v\n",
					jobID, p.Chat, failures, bridgeLiveMaxFailures, err)
				if failures >= bridgeLiveMaxFailures {
					return
				}
				continue
			}
			failures = 0
		}
	}()
}

// buildBridgeMessage merakit waE2E.Message dari payload. Dipisah dari
// pengiriman supaya bisa diuji tanpa WhatsApp (media tetap butuh client
// untuk upload).
func buildBridgeMessage(ctx context.Context, client *whatsmeow.Client, p *bridgejob.Payload) (*waE2E.Message, []whatsmeow.SendRequestExtra, string, error) {
	switch p.Type {
	case bridgejob.TypeText:
		ext := &waE2E.ExtendedTextMessage{Text: proto.String(p.Text)}
		ci := &waE2E.ContextInfo{}
		if len(p.Mentions) > 0 {
			for _, m := range p.Mentions {
				jid, err := types.ParseJID(m)
				if err != nil {
					return nil, nil, "", fmt.Errorf("mention %q tidak valid: %v", m, err)
				}
				ci.MentionedJID = append(ci.MentionedJID, jid.ToNonAD().String())
			}
		}
		if p.QuoteID != "" {
			row, err := store.CRM().LoadByID(p.QuoteID, p.Chat)
			if err != nil {
				return nil, nil, "", fmt.Errorf("quote_id %s tidak ada di arsip chat ini", p.QuoteID)
			}
			quoted, err := row.Message()
			if err != nil {
				return nil, nil, "", fmt.Errorf("quote_id %s gagal di-decode: %v", p.QuoteID, err)
			}
			ci.StanzaID = proto.String(p.QuoteID)
			ci.Participant = proto.String(row.Sender)
			ci.QuotedMessage = store.UnwrapMessage(quoted)
		}
		if len(ci.MentionedJID) > 0 || ci.StanzaID != nil {
			ext.ContextInfo = ci
		}
		return &waE2E.Message{ExtendedTextMessage: ext}, nil, "teks", nil

	case bridgejob.TypeMedia:
		return buildBridgeMedia(ctx, client, p)

	case bridgejob.TypePlayground:
		if n := utf8.RuneCountInString(p.Script); n > playMaxScriptRunes {
			return nil, nil, "", fmt.Errorf("script %d rune, maks %d", n, playMaxScriptRunes)
		}
		spec, errs := playParse(p.Script)
		if len(errs) == 0 {
			errs = playValidate(&spec)
		}
		if len(errs) > 0 {
			return nil, nil, "", fmt.Errorf("script playground tidak valid: %s", strings.Join(errs, "; "))
		}
		msg, extra, err := playRender(ctx, client, spec)
		if err != nil {
			return nil, nil, "", fmt.Errorf("gagal render playground: %w", err)
		}
		return msg, []whatsmeow.SendRequestExtra{extra}, "playground " + playLabel(spec), nil

	case bridgejob.TypeRaw:
		var jm waE2E.Message
		if err := protojson.Unmarshal(p.Raw, &jm); err != nil {
			return nil, nil, "", fmt.Errorf("raw JSON tidak bisa di-parse: %v", err)
		}
		if !hasRunContent(&jm) {
			return nil, nil, "", fmt.Errorf("raw JSON tidak memuat konten yang didukung")
		}
		out, tipe, err := sanitizeRunMessage(&jm)
		if err != nil {
			return nil, nil, "", err
		}
		return out, nil, "raw " + tipe, nil

	case bridgejob.TypePoll:
		opts := make([]*waE2E.PollCreationMessage_Option, 0, len(p.Options))
		for _, o := range p.Options {
			opts = append(opts, &waE2E.PollCreationMessage_Option{OptionName: proto.String(o)})
		}
		selectable := uint32(1)
		if p.Selectable > 1 {
			selectable = uint32(p.Selectable)
		}
		secret := make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			return nil, nil, "", fmt.Errorf("gagal siapkan polling: %v", err)
		}
		return &waE2E.Message{
			PollCreationMessage: &waE2E.PollCreationMessage{
				Name:                   proto.String(p.Question),
				Options:                opts,
				SelectableOptionsCount: proto.Uint32(selectable),
			},
			MessageContextInfo: &waE2E.MessageContextInfo{MessageSecret: secret},
		}, nil, "polling", nil

	case bridgejob.TypeLocation:
		return &waE2E.Message{LocationMessage: &waE2E.LocationMessage{
			DegreesLatitude:  proto.Float64(p.Latitude),
			DegreesLongitude: proto.Float64(p.Longitude),
			Name:             proto.String(p.Name),
			Address:          proto.String(p.Address),
		}}, nil, "lokasi", nil

	case bridgejob.TypeLiveLocation:
		return buildLiveLocationMessage(p, bridgeLiveInitialSequence(p), 0), nil,
			fmt.Sprintf("lokasi live %dm", p.LiveDurationMinutes()), nil

	case bridgejob.TypeContact:
		num := strings.TrimPrefix(strings.TrimSpace(p.ContactNumber), "+")
		vcard := fmt.Sprintf(
			"BEGIN:VCARD\nVERSION:3.0\nN:;%s;;;\nFN:%s\nTEL;type=CELL;type=VOICE;waid=%s:+%s\nEND:VCARD",
			p.ContactName, p.ContactName, num, num)
		return &waE2E.Message{ContactMessage: &waE2E.ContactMessage{
			DisplayName: proto.String(p.ContactName),
			Vcard:       proto.String(vcard),
		}}, nil, "kontak", nil

	case bridgejob.TypeReact:
		sender := p.TargetSender
		if sender == "" {
			row, err := store.CRM().LoadByID(p.TargetID, p.Chat)
			if err != nil {
				return nil, nil, "", fmt.Errorf("target_id %s tidak ada di arsip dan target_sender kosong", p.TargetID)
			}
			sender = row.Sender
		}
		key := &waCommon.MessageKey{
			RemoteJID: proto.String(p.Chat),
			FromMe:    proto.Bool(sender == "bot"),
			ID:        proto.String(p.TargetID),
		}
		if strings.HasSuffix(p.Chat, "@g.us") && sender != "bot" {
			key.Participant = proto.String(sender)
		}
		return &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{
			Key:               key,
			Text:              proto.String(p.Emoji),
			SenderTimestampMS: proto.Int64(time.Now().UnixMilli()),
		}}, nil, "reaksi", nil
	}
	return nil, nil, "", fmt.Errorf("type %q tidak dikenal", p.Type)
}

// bridgeMediaBytes mengambil byte media dari URL atau path VPS.
// Path dibatasi di bawah /root (upload Flora + file repo), tanpa traversal.
func bridgeMediaBytes(ctx context.Context, p *bridgejob.Payload) ([]byte, string, error) {
	if p.URL != "" {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL, nil)
		if err != nil {
			return nil, "", err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, "", fmt.Errorf("gagal unduh media: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, "", fmt.Errorf("unduh media: HTTP %d", resp.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, bridgeMediaMaxSize+1))
		if err != nil {
			return nil, "", fmt.Errorf("gagal baca media: %w", err)
		}
		if len(data) > bridgeMediaMaxSize {
			return nil, "", fmt.Errorf("media melebihi batas %d MiB", bridgeMediaMaxSize>>20)
		}
		name := p.FileName
		if name == "" {
			name = filepath.Base(strings.SplitN(p.URL, "?", 2)[0])
		}
		return data, name, nil
	}
	clean := filepath.Clean(p.Path)
	if !strings.HasPrefix(clean, "/root/") {
		return nil, "", fmt.Errorf("path media harus di bawah /root (upload Flora: %s)", bridgeUploadDir)
	}
	info, err := os.Stat(clean)
	if err != nil {
		return nil, "", fmt.Errorf("file media tidak terbaca: %w", err)
	}
	if info.Size() > bridgeMediaMaxSize {
		return nil, "", fmt.Errorf("media melebihi batas %d MiB", bridgeMediaMaxSize>>20)
	}
	data, err := os.ReadFile(clean)
	if err != nil {
		return nil, "", fmt.Errorf("gagal baca file media: %w", err)
	}
	name := p.FileName
	if name == "" {
		name = filepath.Base(clean)
	}
	return data, name, nil
}

func bridgeMimetype(p *bridgejob.Payload, data []byte, fileName string) string {
	if p.Mimetype != "" {
		return p.Mimetype
	}
	if ext := filepath.Ext(fileName); ext != "" {
		if mt := mime.TypeByExtension(ext); mt != "" {
			return mt
		}
	}
	if mt := http.DetectContentType(data); mt != "" {
		return mt
	}
	switch p.MediaKind {
	case "image":
		return "image/jpeg"
	case "video":
		return "video/mp4"
	case "audio":
		return "audio/ogg; codecs=opus"
	case "sticker":
		return "image/webp"
	}
	return "application/octet-stream"
}

// buildBridgeMedia mengunduh/membaca → upload → merakit pesan media,
// pola yang sama dengan sprBuildMediaMessage.
func buildBridgeMedia(ctx context.Context, client *whatsmeow.Client, p *bridgejob.Payload) (*waE2E.Message, []whatsmeow.SendRequestExtra, string, error) {
	if client == nil {
		return nil, nil, "", fmt.Errorf("client tidak tersedia untuk upload media")
	}
	data, fileName, err := bridgeMediaBytes(ctx, p)
	if err != nil {
		return nil, nil, "", err
	}
	if len(data) == 0 {
		return nil, nil, "", fmt.Errorf("media kosong")
	}
	mediaType := map[string]whatsmeow.MediaType{
		"image":    whatsmeow.MediaImage,
		"video":    whatsmeow.MediaVideo,
		"audio":    whatsmeow.MediaAudio,
		"document": whatsmeow.MediaDocument,
		"sticker":  whatsmeow.MediaImage, // pola SPR: stiker upload sebagai image keys
	}[p.MediaKind]
	uploaded, err := client.Upload(ctx, data, mediaType)
	if err != nil {
		return nil, nil, "", fmt.Errorf("gagal upload media: %w", err)
	}
	mimeType := bridgeMimetype(p, data, fileName)
	now := time.Now().Unix()

	switch p.MediaKind {
	case "image":
		out := &waE2E.ImageMessage{
			URL: proto.String(uploaded.URL), DirectPath: proto.String(uploaded.DirectPath),
			MediaKey: uploaded.MediaKey, MediaKeyTimestamp: proto.Int64(now),
			Mimetype: proto.String(mimeType), FileEncSHA256: uploaded.FileEncSHA256,
			FileSHA256: uploaded.FileSHA256, FileLength: proto.Uint64(uploaded.FileLength),
		}
		if p.Caption != "" {
			out.Caption = proto.String(p.Caption)
		}
		if thumb := messaging.InlineThumbForImage(data); len(thumb) > 0 {
			out.JPEGThumbnail = thumb
		}
		if cfg, _, cerr := image.DecodeConfig(bytes.NewReader(data)); cerr == nil && cfg.Width > 0 {
			out.Width = proto.Uint32(uint32(cfg.Width))
			out.Height = proto.Uint32(uint32(cfg.Height))
		}
		return &waE2E.Message{ImageMessage: out}, nil, "gambar", nil
	case "video":
		out := &waE2E.VideoMessage{
			URL: proto.String(uploaded.URL), DirectPath: proto.String(uploaded.DirectPath),
			MediaKey: uploaded.MediaKey, MediaKeyTimestamp: proto.Int64(now),
			Mimetype: proto.String(mimeType), FileEncSHA256: uploaded.FileEncSHA256,
			FileSHA256: uploaded.FileSHA256, FileLength: proto.Uint64(uploaded.FileLength),
		}
		if p.Caption != "" {
			out.Caption = proto.String(p.Caption)
		}
		if thumb := messaging.InlineThumbForVideo(ctx, data); len(thumb) > 0 {
			out.JPEGThumbnail = thumb
		}
		return &waE2E.Message{VideoMessage: out}, nil, "video", nil
	case "audio":
		out := &waE2E.AudioMessage{
			URL: proto.String(uploaded.URL), DirectPath: proto.String(uploaded.DirectPath),
			MediaKey: uploaded.MediaKey, MediaKeyTimestamp: proto.Int64(now),
			Mimetype: proto.String(mimeType), FileEncSHA256: uploaded.FileEncSHA256,
			FileSHA256: uploaded.FileSHA256, FileLength: proto.Uint64(uploaded.FileLength),
			PTT: proto.Bool(p.PTT),
		}
		// Audio tidak mendukung caption di WhatsApp; caption diabaikan.
		return &waE2E.Message{AudioMessage: out}, nil, "audio", nil
	case "document":
		if fileName == "" || fileName == "." || fileName == "/" {
			fileName = "document"
		}
		out := &waE2E.DocumentMessage{
			URL: proto.String(uploaded.URL), DirectPath: proto.String(uploaded.DirectPath),
			MediaKey: uploaded.MediaKey, MediaKeyTimestamp: proto.Int64(now),
			Mimetype: proto.String(mimeType), FileEncSHA256: uploaded.FileEncSHA256,
			FileSHA256: uploaded.FileSHA256, FileLength: proto.Uint64(uploaded.FileLength),
			FileName: proto.String(fileName),
		}
		if p.Caption != "" {
			out.Caption = proto.String(p.Caption)
		}
		return &waE2E.Message{DocumentMessage: out}, nil, "dokumen", nil
	case "sticker":
		out := &waE2E.StickerMessage{
			URL: proto.String(uploaded.URL), DirectPath: proto.String(uploaded.DirectPath),
			MediaKey: uploaded.MediaKey, MediaKeyTimestamp: proto.Int64(now),
			Mimetype: proto.String(mimeType), FileEncSHA256: uploaded.FileEncSHA256,
			FileSHA256: uploaded.FileSHA256, FileLength: proto.Uint64(uploaded.FileLength),
		}
		return &waE2E.Message{StickerMessage: out}, nil, "stiker", nil
	}
	return nil, nil, "", fmt.Errorf("media_kind %q tidak dikenal", p.MediaKind)
}
