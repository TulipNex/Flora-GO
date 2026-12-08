module wabot-go

go 1.27.3

require (
	github.com/bogdanfinn/fhttp v0.6.9
	github.com/bogdanfinn/tls-client v1.16.0
	github.com/coder/websocket v1.8.15
	github.com/google/uuid v1.6.0
	github.com/jellydator/ttlcache/v3 v3.4.1
	github.com/joho/godotenv v1.5.1
	github.com/ledongthuc/pdf v0.0.0-20260907135840-6c8c28e0e8a0
	github.com/mdp/qrterminal/v3 v3.2.1
	github.com/pdfcpu/pdfcpu v0.16.1
	github.com/polymorfa/hypermeow v0.0.0-20261010085506-b0e8e85a4075
	github.com/polymorfa/libsignal-protocol-go v0.2.3-0.20260806162910-a2adef2e8a11
	github.com/purpshell/meowcaller v0.0.0-20261208073839-59cb69003f2b
	github.com/robertkrimen/otto v0.5.1
	github.com/skip2/go-qrcode v0.0.0-20200617195104-da1b6568686e
	github.com/xuri/excelize/v2 v2.11.0
	golang.org/x/image v0.46.0
	golang.org/x/net v0.61.0
	golang.org/x/sync v0.24.0
	golang.org/x/time v0.10.0
	google.golang.org/protobuf v1.36.12
	modernc.org/sqlite v1.58.0
)

require (
	filippo.io/edwards25519 v1.2.0 // indirect
	github.com/andybalholm/brotli v1.2.0 // indirect
	github.com/bdandy/go-errors v1.2.2 // indirect
	github.com/bdandy/go-socks4 v1.2.3 // indirect
	github.com/bogdanfinn/quic-go-utls v1.0.10-utls // indirect
	github.com/bogdanfinn/utls v1.7.8-barnius // indirect
	github.com/bogdanfinn/websocket v1.5.6-barnius // indirect
	github.com/clipperhouse/uax29/v2 v2.7.0 // indirect
	github.com/cloudflare/circl v1.6.2 // indirect
	github.com/dustin/go-humanize v1.0.1 // indirect
	github.com/hajimehoshi/go-mp3 v0.3.4 // indirect
	github.com/hhrutter/tiff v1.0.7 // indirect
	github.com/klauspost/compress v1.18.2 // indirect
	github.com/mattn/go-colorable v0.1.14 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/mattn/go-runewidth v0.0.30 // indirect
	github.com/ncruces/go-strftime v1.0.0 // indirect
	github.com/petermattis/goid v0.0.0-20260918085751-abfca077860b // indirect
	github.com/pion/datachannel v1.6.0 // indirect
	github.com/pion/dtls/v3 v3.1.2 // indirect
	github.com/pion/logging v0.2.4 // indirect
	github.com/pion/opus v0.1.0 // indirect
	github.com/pion/randutil v0.1.0 // indirect
	github.com/pion/sctp v1.9.4 // indirect
	github.com/pion/transport/v4 v4.0.1 // indirect
	github.com/quic-go/qpack v0.6.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/richardlehane/mscfb v1.0.7 // indirect
	github.com/richardlehane/msoleps v1.0.6 // indirect
	github.com/rs/zerolog v1.35.1 // indirect
	github.com/tam7t/hpkp v0.0.0-20160821193359-2b70b4024ed5 // indirect
	github.com/tiendc/go-deepcopy v1.7.2 // indirect
	github.com/xuri/efp v0.0.1 // indirect
	github.com/xuri/nfp v0.0.2-0.20250530014748-2ddeb826f9a9 // indirect
	go.mau.fi/util v0.11.0 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
	golang.org/x/crypto v0.58.0 // indirect
	golang.org/x/exp v0.0.0-20261014143641-f0251eb4aa3e // indirect
	golang.org/x/sys v0.49.0 // indirect
	golang.org/x/term v0.47.0 // indirect
	golang.org/x/text v0.43.0 // indirect
	gopkg.in/sourcemap.v1 v1.0.5 // indirect
	modernc.org/libc v1.75.6 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.12.1 // indirect
	rsc.io/qr v0.2.0 // indirect
)

// replace hypermeow dengan clone lokal ter-patch (third_party/hypermeow,
// pin 6e3f26d = require di atas). Dua perubahan kecil di send.go:
//   1) buildNativeFlowBizNode selalu mengirim native_flow name="mixed"
//      (paritas Baileys) karena derivasi nama dari tombol ditolak server
//      (473/405).
//   2) getButtonTypeFromMessage juga mengenali carouselMessage sebagai
//      "native_flow" — patch EKSPERIMEN untuk .carouseltest (agar carousel
//      ikut dapat node `biz`); hapus bila uji varian B tak diperlukan.
// Saat update fork: ulangi clone dangkal di pin baru + terapkan ulang patch
// (diff kecil di send.go), lalu sesuaikan require + komentar ini.
replace github.com/polymorfa/hypermeow => ./third_party/hypermeow

// replace meowcaller dengan salinan lokal ter-patch (third_party/meowcaller, pin
// 59cb690 = require di atas, rilis 8 Des 2026). Patch lokal yang dipertahankan:
// - rtp/h264.go + engine_media.go: fragmentasi video per NAL (single NAL /
//   STAP-A untuk SPS+PPS / FU-A untuk NAL besar), karena penerima WhatsApp
//   men-depacketize per NAL dan hanya mengenali IDR dari NAL slice — versi
//   lama membuat setiap frame terlihat seperti SPS sehingga panggilan
//   tersambung tapi gambar tidak pernah tampil.
// - engine.go: sendCallerTransport (jawab accept dengan transport) dan
//   sendCallerRelayLatency (umumkan relay ke callee), plus penanganan ack
//   relaylatency/transport; diagRelayEndpoints; dukungan relay lintas-region
//   (xtoken_id/xpop, c2r_rtt, xrtt_ms, raw te2).
// - engine_media.go: jangan majukan panggilan 1:1 ke Connecting saat media
//   pre-warm (supaya Ringing dan caller transport tidak terlewat); diagnostik
//   STUN allocate (sukses/gagal/tipe tak dikenal).
// - stun/stun.go: ParseStunError (kode + alasan) dan StunMessageTypeName.
// Saat update fork: clone di pin baru, terapkan ulang patch, sesuaikan require.
replace github.com/purpshell/meowcaller => ./third_party/meowcaller
