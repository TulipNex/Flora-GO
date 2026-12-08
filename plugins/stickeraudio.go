package plugins

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"wabot-go/internal/config"
	"wabot-go/internal/heavy"
	"wabot-go/internal/logfmt"
	"wabot-go/internal/store"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/proto/waE2E"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

func init() {
	registerPlugin(RegisterStickerAudio)
}

// maxStickerAudioVideoSeconds membatasi video yang dijadikan sumber audio.
// Sengaja sama dengan batas stiker video agar beban CPU tetap wajar.
const maxStickerAudioVideoSeconds = 10

// stickerAudioCropMode menentukan cara frame video non-1:1 dipaskan ke
// kanvas stiker persegi 512x512. Zero value = fit (letterbox transparan,
// perilaku lama); mode lain memotong frame ke kotak 1:1 pada posisi tertentu.
type stickerAudioCropMode int

const (
	stickerAudioCropFit stickerAudioCropMode = iota
	stickerAudioCropCenter
	stickerAudioCropTop
	stickerAudioCropBottom
	stickerAudioCropLeft
	stickerAudioCropRight
)

// parseStickerAudioCrop membaca flag crop dari argumen pertama command.
// Hanya argumen pertama yang dicek, dan argumen tak dikenal sengaja
// diabaikan (dianggap fit) supaya caption bebas seperti ".sa lucu" tetap
// diproses seperti sebelum flag ini ada.
func parseStickerAudioCrop(args []string) stickerAudioCropMode {
	if len(args) == 0 {
		return stickerAudioCropFit
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "crop":
		return stickerAudioCropCenter
	case "up":
		return stickerAudioCropTop
	case "bottom":
		return stickerAudioCropBottom
	case "left":
		return stickerAudioCropLeft
	case "right":
		return stickerAudioCropRight
	default:
		return stickerAudioCropFit
	}
}

// stickerAudioVideoFilter merakit filter -vf untuk frame video stiker.
// Mode fit mempertahankan perilaku lama (scale-down + pad transparan); mode
// crop memotong ke persegi 1:1 lebih dulu baru diskalakan ke 512x512, jadi
// tidak ada area transparan. Ekspresi min() butuh koma yang di-escape (\,)
// karena koma adalah pemisah filter di filtergraph ffmpeg.
func stickerAudioVideoFilter(mode stickerAudioCropMode) string {
	const square = `min(iw\,ih)`
	switch mode {
	case stickerAudioCropCenter:
		return fmt.Sprintf("fps=fps=10,crop=%s:%s,scale=512:512,format=rgba", square, square)
	case stickerAudioCropTop:
		return fmt.Sprintf("fps=fps=10,crop=%s:%s:(iw-ow)/2:0,scale=512:512,format=rgba", square, square)
	case stickerAudioCropBottom:
		return fmt.Sprintf("fps=fps=10,crop=%s:%s:(iw-ow)/2:ih-oh,scale=512:512,format=rgba", square, square)
	case stickerAudioCropLeft:
		return fmt.Sprintf("fps=fps=10,crop=%s:%s:0:(ih-oh)/2,scale=512:512,format=rgba", square, square)
	case stickerAudioCropRight:
		return fmt.Sprintf("fps=fps=10,crop=%s:%s:iw-ow:(ih-oh)/2,scale=512:512,format=rgba", square, square)
	default:
		return "fps=fps=10,scale=512:512:force_original_aspect_ratio=decrease," +
			"pad=512:512:(ow-iw)/2:(oh-ih)/2:color=0x00000000,format=rgba"
	}
}

func RegisterStickerAudio(r *Registry) {
	r.Register(Command{
		Name:        "stickeraudio",
		Aliases:     []string{"sa", "saud"},
		Description: "Buat stiker audio dari video (flag: crop|up|bottom|left|right)",
		Category:    CategoryMedia,
		Handler: func(ctx context.Context, mctx *store.MessageContext) error {
			// Flag crop dibaca lebih dulu sebelum download/convert video.
			cropMode := parseStickerAudioCrop(mctx.Args)
			// Sama seperti .sticker: video bisa dikirim langsung dengan caption
			// command, atau di-reply lalu ketik .sa.
			var videoMsg *waE2E.VideoMessage
			if msg := store.UnwrapMessage(mctx.RawEvt.Message); msg != nil {
				videoMsg = msg.GetVideoMessage()
			}
			if videoMsg == nil {
				if quoted := store.UnwrapMessage(store.ExtractQuotedMessage(mctx.RawEvt)); quoted != nil {
					videoMsg = quoted.GetVideoMessage()
				}
			}
			if videoMsg == nil {
				return store.ReplyText(ctx, mctx, "Reply atau kirim video dengan caption .sa [crop|up|bottom|left|right]")
			}
			if videoMsg.GetSeconds() > maxStickerAudioVideoSeconds {
				return store.ReplyText(ctx, mctx, fmt.Sprintf("Video kepanjangan (maks %d detik)", maxStickerAudioVideoSeconds))
			}
			data, err := mctx.Client.Download(ctx, videoMsg)
			if err != nil {
				logfmt.Warn("stickeraudio: download gagal (%v)\n", err)
				return store.ReplyText(ctx, mctx, "Gagal download video")
			}

			ext := videoInputExt(videoMsg.GetMimetype())
			opusBytes, targetDur, seconds, err := convertMediaToOpus(ctx, data, ext, maxStickerAudioVideoSeconds)
			if err != nil {
				logfmt.Warn("stickeraudio: convert audio gagal (%v)\n", err)
				return store.ReplyText(ctx, mctx, "Gagal convert audio")
			}
			// Stiker animasi berasal dari video yang sama — tidak ada lagi
			// bergantung pada file lokal menu.jpg di bot.
			webpBytes, err := convertVideoToAnimatedStickerWebp(ctx, data, ext, targetDur, cropMode)
			if err != nil {
				logfmt.Warn("stickeraudio: webp gagal (%v)\n", err)
				return store.ReplyText(ctx, mctx, "Gagal convert sticker")
			}
			// Metadata packname/author mengikuti .sticker/.swm.
			webpBytes, err = store.WriteStickerExif(
				webpBytes,
				config.ResolveStickerPackname(),
				config.ResolveStickerAuthor(mctx.SenderPushName()),
			)
			if err != nil {
				logfmt.Warn("stickeraudio: exif gagal (%v)\n", err)
				return store.ReplyText(ctx, mctx, "Gagal siapkan stiker")
			}

			// upload audio & sticker
			aUp, err := mctx.Client.Upload(ctx, opusBytes, whatsmeow.MediaAudio)
			if err != nil {
				logfmt.Warn("stickeraudio: upload audio gagal (%v)\n", err)
				return store.ReplyText(ctx, mctx, "Upload audio gagal")
			}
			sUp, err := mctx.Client.Upload(ctx, webpBytes, whatsmeow.MediaImage)
			if err != nil {
				logfmt.Warn("stickeraudio: upload sticker gagal (%v)\n", err)
				return store.ReplyText(ctx, mctx, "Upload sticker gagal")
			}

			ts := time.Now().Unix()
			audioBytes, err := buildStickerAudioAudioBytes(aUp, ts, seconds)
			if err != nil {
				logfmt.Warn("stickeraudio: build audio gagal (%v)\n", err)
				return store.ReplyText(ctx, mctx, "Gagal rakit audio")
			}
			stickerBytes, err := buildStickerAudioStickerBytes(sUp, ts, audioBytes)
			if err != nil {
				logfmt.Warn("stickeraudio: build sticker gagal (%v)\n", err)
				return store.ReplyText(ctx, mctx, "Gagal rakit sticker")
			}

			// hypermeow terbaru sudah mengekspos field 134 sebagai
			// AudioStickerMessage (*FutureProofMessage), jadi tidak perlu
			// lagi menyuntik unknown field. StickerMessage di-unmarshal dari
			// bytes agar field 17/26 tambahan tetap terbawa sebagai unknown
			// fields saat di-marshal ulang.
			stickerMsg := &waE2E.StickerMessage{}
			if err := proto.Unmarshal(stickerBytes, stickerMsg); err != nil {
				return store.ReplyText(ctx, mctx, "Gagal unmarshal sticker")
			}
			msg := &waE2E.Message{
				MessageContextInfo: &waE2E.MessageContextInfo{
					MessageSecret: random32(),
				},
				StickerMessage: stickerMsg,
				AudioStickerMessage: &waE2E.FutureProofMessage{
					Message: &waE2E.Message{StickerMessage: stickerMsg},
				},
			}

			if _, err := mctx.Client.SendMessage(ctx, mctx.Chat, msg); err != nil {
				logfmt.Warn("stickeraudio: kirim gagal (%v)\n", err)
				return store.ReplyText(ctx, mctx, "Gagal kirim audio sticker")
			}
			store.LogOutgoing(mctx, "stickeraudio", "video->audio-sticker")
			return nil
		},
	})
}

// ldField = length-delimited protobuf field (wire type 2). Sama dengan
// helper ld() di implementasi Baileys: tag(field,2) + panjang + isi.
func ldField(field protowire.Number, body []byte) []byte {
	out := protowire.AppendTag(nil, field, protowire.BytesType)
	out = protowire.AppendBytes(out, body)
	return out
}

// mediaDomainInfo menyisipkan field 74 berisi [0x08 0x01] + field 2 (mediaKey),
// mengikuti bentuk payload Baileys.
func mediaDomainInfo(key []byte) []byte {
	body := []byte{0x08, 0x01}
	body = append(body, ldField(2, key)...)
	return ldField(74, body)
}

func buildStickerAudioAudioBytes(up whatsmeow.UploadResponse, ts int64, seconds uint32) ([]byte, error) {
	am := &waE2E.AudioMessage{
		URL:               proto.String(up.URL),
		Mimetype:          proto.String("audio/ogg; codecs=opus"),
		FileSHA256:        up.FileSHA256,
		FileEncSHA256:     up.FileEncSHA256,
		FileLength:        proto.Uint64(up.FileLength),
		Seconds:           proto.Uint32(seconds),
		PTT:               proto.Bool(true),
		Waveform:          generateWaveform(up.MediaKey, 64),
		MediaKey:          up.MediaKey,
		DirectPath:        proto.String(up.DirectPath),
		MediaKeyTimestamp: proto.Int64(ts),
	}
	b, err := proto.Marshal(am)
	if err != nil {
		return nil, err
	}
	return append(b, ldField(17, mediaDomainInfo(up.MediaKey))...), nil
}

func buildStickerAudioStickerBytes(up whatsmeow.UploadResponse, ts int64, audioBytes []byte) ([]byte, error) {
	sm := &waE2E.StickerMessage{
		URL:               proto.String(up.URL),
		Mimetype:          proto.String("image/webp"),
		FileSHA256:        up.FileSHA256,
		FileEncSHA256:     up.FileEncSHA256,
		MediaKey:          up.MediaKey,
		Height:            proto.Uint32(512),
		Width:             proto.Uint32(512),
		DirectPath:        proto.String(up.DirectPath),
		FileLength:        proto.Uint64(up.FileLength),
		MediaKeyTimestamp: proto.Int64(ts),
		IsAnimated:        proto.Bool(true),
		StickerSentTS:     proto.Int64(time.Now().UnixMilli()),
	}
	b, err := proto.Marshal(sm)
	if err != nil {
		return nil, err
	}
	// field 17 berisi mediaDomainInfo + field 82 = 13001 (varint);
	// field 26 berisi AudioMessage langsung (satu of Audio pada
	// StickerMessage). Membungkusnya dengan ld(1, ...) justru merusak URL.
	extra := protowire.AppendVarint(nil, 13001)
	b = append(b, ldField(17, append(mediaDomainInfo(up.MediaKey), ldField(82, extra)...))...)
	return append(b, ldField(26, audioBytes)...), nil
}

func random32() []byte {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return make([]byte, 32)
	}
	return b
}

// generateWaveform membentuk waveform deterministik pendek untuk AudioMessage
// (mengikuti bentuk plugin saudio Zapo) dari mediaKey hasil upload.
func generateWaveform(seed []byte, length int) []byte {
	out := make([]byte, length)
	for i := range out {
		var b byte
		if len(seed) > 0 {
			b = seed[(i*19+7)%len(seed)]
		} else {
			b = byte(i * 11)
		}
		out[i] = 18 + (b % 76)
	}
	return out
}

// videoInputExt memilih ekstensi file sementara berdasarkan mimetype video
// supaya ffmpeg tidak perlu menebak container dari byte.
func videoInputExt(mimetype string) string {
	switch {
	case strings.Contains(mimetype, "quicktime"):
		return ".mov"
	case strings.Contains(mimetype, "webm"):
		return ".webm"
	case strings.Contains(mimetype, "x-matroska"), strings.Contains(mimetype, "mkv"):
		return ".mkv"
	default:
		return ".mp4"
	}
}

// convertVideoToAnimatedStickerWebp meng-encode video ke WebP animasi
// 512x512, 10fps, maks 10 detik. targetDuration disamakan dengan durasi
// audio hasil encode supaya video dan audio tidak drift setelah diputar
// berulang. cropMode menentukan apakah frame non-1:1 di-pad (fit) atau
// dipotong ke kotak 1:1. IsAnimated akan ditandai true saat pesan dirakit.
func convertVideoToAnimatedStickerWebp(ctx context.Context, input []byte, ext string, targetDuration float64, cropMode stickerAudioCropMode) ([]byte, error) {
	baseTmp, err := store.BotTempDir()
	if err != nil {
		return nil, err
	}
	tmpDir, err := os.MkdirTemp(baseTmp, "saudio-anim-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	inPath := filepath.Join(tmpDir, "in"+ext)
	outPath := filepath.Join(tmpDir, "anim.webp")
	if err := os.WriteFile(inPath, input, 0644); err != nil {
		return nil, err
	}
	if targetDuration <= 0 || targetDuration > maxStickerAudioVideoSeconds {
		targetDuration = maxStickerAudioVideoSeconds
	}
	cmd := exec.Command("ffmpeg", "-y", "-i", inPath,
		"-vcodec", "libwebp", "-filter:v", stickerAudioVideoFilter(cropMode),
		"-loop", "0", "-preset", "default", "-an",
		"-ss", "0", "-t", fmt.Sprintf("%g", targetDuration), outPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	release, acqErr := heavy.AcquireTranscode(ctx)
	if acqErr != nil {
		return nil, acqErr
	}
	defer release()
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("ffmpeg: %v (%s)", err, stderr.String())
	}
	// Durasi WebP tepat sama dengan target by construction: filter fps=10
	// memberi tiap frame 100ms, dan target kelipatan 0.1 detik, jadi jumlah
	// frame = target*10. (ffprobe tidak bisa membaca durasi WebP, jadi tidak
	// ada probe verifikasi di sini seperti pada Opus.)
	return os.ReadFile(outPath)
}

// probeAudioDuration mengambil durasi hasil encode dari container Ogg,
// bukan dari metadata video (yang bisa tidak persis).
func probeAudioDuration(path string) (float64, error) {
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1", path).Output()
	if err != nil {
		return 0, err
	}
	return strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
}

// stickerAudioTargetDuration membulatkan durasi ke kelipatan 0.1 detik —
// grid frame WebP 10fps — supaya durasi audio Opus dan animasi WebP sama
// persis. Sebelumnya WebP dipotong ke pembulatan detik (mis. audio 3.4 dtk
// -> WebP 3.0 dtk), selisih sampai 0.5 dtk per putaran menumpuk tiap loop
// dan audio makin ketinggalan. Dibatasi 0.1..10 detik.
func stickerAudioTargetDuration(srcDur float64) float64 {
	if srcDur <= 0 || math.IsNaN(srcDur) || math.IsInf(srcDur, 0) {
		return 1
	}
	t := math.Round(srcDur*10) / 10
	if t < 0.1 {
		t = 0.1
	}
	if t > maxStickerAudioVideoSeconds {
		t = maxStickerAudioVideoSeconds
	}
	return t
}

// convertMediaToOpus mengekstrak audio dari video lalu meng-encode ke
// Ogg/Opus dengan durasi yang SAMA PERSIS dengan animasi WebP: satu target
// durasi (kelipatan 0.1 detik, grid frame 10fps) dipakai untuk memotong
// (-t) DAN mengisi (apad) audio, lalu target yang sama dipakai WebP.
// Mengembalikan bytes Opus, durasi target (float, untuk WebP), dan Seconds
// (uint32 pembulatan, untuk metadata AudioMessage).
func convertMediaToOpus(ctx context.Context, input []byte, ext string, limit float64) ([]byte, float64, uint32, error) {
	baseTmp, err := store.BotTempDir()
	if err != nil {
		return nil, 0, 0, err
	}
	tmpDir, err := os.MkdirTemp(baseTmp, "saudio-*")
	if err != nil {
		return nil, 0, 0, err
	}
	defer os.RemoveAll(tmpDir)

	inPath := filepath.Join(tmpDir, "in"+ext)
	outPath := filepath.Join(tmpDir, "out.ogg")
	if err := os.WriteFile(inPath, input, 0644); err != nil {
		return nil, 0, 0, err
	}

	// Satu target durasi untuk audio DAN video: probe durasi video sumber,
	// bulatkan ke grid 0.1 detik. Kalau probe gagal, pakai limit sebagai
	// target (dibatasi maks 10 detik).
	target := limit
	if target <= 0 || target > maxStickerAudioVideoSeconds {
		target = maxStickerAudioVideoSeconds
	}
	if srcDur, perr := probeAudioDuration(inPath); perr == nil {
		target = stickerAudioTargetDuration(srcDur)
	} else {
		logfmt.Warn("stickeraudio: probe durasi video gagal (%v), pakai target %.1f detik\n", perr, target)
	}
	if limit > 0 && target > limit {
		target = limit
	}
	targetStr := fmt.Sprintf("%g", target)

	baseArgs := []string{"-y", "-i", inPath, "-map_metadata", "-1", "-t", targetStr}
	// Ogg/Opus mengikuti preset plugin saudio Zapo: timestamp mulai dari nol,
	// mono 48k, VBR. Beberapa versi player WhatsApp menolak stream Opus yang
	// punya PTS negatif/awal bukan nol, jadi ini sengaja disamakan.
	// apad=whole_dur mengisi audio yang lebih pendek dari target dengan
	// hening supaya durasi hasil encode tepat sama dengan target.
	baseArgs = append(baseArgs,
		"-af", "aresample=48000:async=1:first_pts=0,apad=whole_dur="+targetStr,
		"-c:a", "libopus", "-b:a", "48k", "-vbr", "on",
		"-compression_level", "10", "-ar", "48000", "-ac", "1",
		"-application", "audio", "-avoid_negative_ts", "make_zero",
		outPath)

	release, acqErr := heavy.AcquireTranscode(ctx)
	if acqErr != nil {
		return nil, 0, 0, acqErr
	}
	defer release()

	// Coba pemetaan stream audio eksplisit dulu; sebagian MP4 punya stream
	// audio di index lain sehingga 0:a:0 gagal. Fallback membiarkan ffmpeg
	// memilih audio default dengan -vn.
	attempts := [][]string{
		append(append([]string{}, baseArgs[:3]...), append([]string{"-vn", "-map", "0:a:0"}, baseArgs[3:]...)...),
		append(append([]string{}, baseArgs[:3]...), append([]string{"-vn"}, baseArgs[3:]...)...),
	}
	var lastErr error
	for i, args := range attempts {
		var stderr bytes.Buffer
		cmd := exec.Command("ffmpeg", args...)
		cmd.Stderr = &stderr
		if err := cmd.Run(); err == nil {
			lastErr = nil
			break
		} else {
			lastErr = fmt.Errorf("ffmpeg: %v (%s)", err, stderr.String())
			logfmt.Warn("stickeraudio: ffmpeg attempt %d gagal (%v)\n", i+1, lastErr)
		}
	}
	if lastErr != nil {
		return nil, 0, 0, lastErr
	}

	opus, err := os.ReadFile(outPath)
	if err != nil {
		return nil, 0, 0, err
	}
	// Verifikasi: durasi Opus hasil encode harus sama dengan target
	// (toleransi setengah frame WebP = 0.05 detik). Kalau meleset, tetap
	// lanjut dengan target — WebP memakai target — tapi catat di log.
	if dur, derr := probeAudioDuration(outPath); derr == nil {
		if math.Abs(dur-target) > 0.05 {
			logfmt.Warn("stickeraudio: durasi opus %.2f != target %.2f\n", dur, target)
		}
	} else {
		logfmt.Warn("stickeraudio: probe durasi opus gagal (%v)\n", derr)
	}
	seconds := uint32(math.Round(target))
	if seconds < 1 {
		seconds = 1
	}
	return opus, target, seconds, nil
}
