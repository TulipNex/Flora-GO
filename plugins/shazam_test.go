package plugins

import (
	"context"
	"strings"
	"testing"

	"wabot-go/internal/external"
	"wabot-go/internal/messaging"

	"github.com/polymorfa/hypermeow/proto/waE2E"
	"github.com/polymorfa/hypermeow/types/events"
	"google.golang.org/protobuf/proto"
)

// TestShazamTrackCaptionBersih memastikan kartu hasil tidak lagi memuat link
// Spotify maupun instruksi manual ("unduh", ".sp"). Saat kartu memuat tombol
// lirik, hint ".lrc" juga tidak boleh muncul; tanpa tombol, hint itu tetap.
func TestShazamTrackCaptionBersih(t *testing.T) {
	track := &external.ShazamTrack{
		Title:       "Bohemian Rhapsody",
		Artist:      "Queen",
		Album:       "A Night at the Opera",
		ReleaseYear: "1975",
		Genres:      "Rock",
		HasLyrics:   true,
	}
	got := shazamTrackCaption(track, true)

	for _, bad := range []string{"Spotify", "spotify", "unduh", ".sp ", ".shazam", "open.spotify.com", ".lrc"} {
		if strings.Contains(got, bad) {
			t.Errorf("caption masih memuat %q:\n%s", bad, got)
		}
	}
	for _, want := range []string{"Bohemian Rhapsody", "Queen", "A Night at the Opera", "1975", "Rock", "Lirik tersedia"} {
		if !strings.Contains(got, want) {
			t.Errorf("caption kehilangan %q:\n%s", want, got)
		}
	}

	// Tanpa tombol lirik (mis. track tanpa Spotify): hint command tetap ada.
	got = shazamTrackCaption(track, false)
	if !strings.Contains(got, ".lrc") {
		t.Errorf("caption tanpa tombol lirik kehilangan hint .lrc:\n%s", got)
	}
}

// TestShazamTrackButtons memastikan pilihan tombol: track Spotify → tiga
// quick_reply (Unduh + Lirik plain + Lirik sinkron) membawa track ID; tanpa
// track → satu cta_url "Buka Spotify".
func TestShazamTrackButtons(t *testing.T) {
	const trackID = "4uLU6hMCjMI75M1A2tKUQC"
	btns, ok := shazamTrackButtons("https://open.spotify.com/track/"+trackID, true)
	if !ok {
		t.Fatal("tombol kartu tidak terbentuk")
	}
	wantIDs := []string{
		shazamTapPrefix + trackID,
		shazamLyricPlainPrefix + trackID,
		shazamLyricSyncedPrefix + trackID,
	}
	wantLabels := []string{"Unduh", "Lirik plain", "Lirik sinkron"}
	if len(btns) != len(wantIDs) {
		t.Fatalf("jumlah tombol = %d, mau %d", len(btns), len(wantIDs))
	}
	for i, btn := range btns {
		if btn.Name != messaging.NFQuickReply {
			t.Errorf("tombol %d nama = %q, mau %q", i, btn.Name, messaging.NFQuickReply)
			continue
		}
		params, _ := btn.Params.(map[string]string)
		if params["display_text"] != wantLabels[i] {
			t.Errorf("tombol %d display = %q, mau %q", i, params["display_text"], wantLabels[i])
		}
		if params["id"] != wantIDs[i] {
			t.Errorf("tombol %d id = %q, mau %q", i, params["id"], wantIDs[i])
		}
	}

	search := shazamSpotifySearchURL("AC/DC", "Back In Black")
	btns, ok = shazamTrackButtons(search, false)
	if !ok || len(btns) != 1 {
		t.Fatalf("tombol Buka Spotify = (%d,%v), mau (1,true)", len(btns), ok)
	}
	if btns[0].Name != messaging.NFCTAURL {
		t.Fatalf("nama tombol = %q, mau %q", btns[0].Name, messaging.NFCTAURL)
	}
	params, _ := btns[0].Params.(map[string]string)
	if params["display_text"] != "Buka Spotify" {
		t.Errorf("display = %q", params["display_text"])
	}
	if params["url"] != search {
		t.Errorf("url = %q, mau %q", params["url"], search)
	}

	if _, ok := shazamTrackButtons("", false); ok {
		t.Error("link kosong seharusnya tidak menghasilkan tombol")
	}
	if _, ok := shazamTrackButtons("https://open.spotify.com/track/id-aneh!", true); ok {
		t.Error("track ID tidak valid seharusnya tidak menghasilkan tombol")
	}
}

// TestLrcButtonTap memastikan prefix tombol lirik dari kartu Shazam DAN cover
// Spotify terurai ke mode yang benar, dan tombol lain (Unduh/pdfmerge) tidak
// ikut tertangkap.
func TestLrcButtonTap(t *testing.T) {
	const trackID = "4uLU6hMCjMI75M1A2tKUQC"
	cases := []struct {
		id   string
		mode lrcMode
	}{
		{shazamLyricPlainPrefix + trackID, lrcPlain},
		{shazamLyricSyncedPrefix + trackID, lrcSynced},
		{spotifyLyricPlainPrefix + trackID, lrcPlain},
		{spotifyLyricSyncedPrefix + trackID, lrcSynced},
	}
	for _, c := range cases {
		mode, id, ok := lrcButtonTap(c.id)
		if !ok || id != trackID || mode != c.mode {
			t.Errorf("tap %q = (%v,%q,%v), mau (%v,%q,true)", c.id, mode, id, ok, c.mode, trackID)
		}
	}
	for _, other := range []string{shazamTapPrefix + trackID, "pdfmerge:gabung", "spotify:pick:1", ""} {
		if _, _, ok := lrcButtonTap(other); ok {
			t.Errorf("id %q seharusnya bukan tombol lirik", other)
		}
	}
}

// TestSpotifyCoverButtons memastikan cover unduhan Spotify membawa dua tombol
// lirik saat track ID valid, dan tidak ada tombol saat ID kosong/rusak.
func TestSpotifyCoverButtons(t *testing.T) {
	const trackID = "4uLU6hMCjMI75M1A2tKUQC"
	btns := spotifyCoverButtons(trackID)
	if len(btns) != 2 {
		t.Fatalf("jumlah tombol = %d, mau 2", len(btns))
	}
	wantIDs := []string{spotifyLyricPlainPrefix + trackID, spotifyLyricSyncedPrefix + trackID}
	wantLabels := []string{"Lirik plain", "Lirik sinkron"}
	for i, btn := range btns {
		if btn.Name != messaging.NFQuickReply {
			t.Errorf("tombol %d nama = %q, mau %q", i, btn.Name, messaging.NFQuickReply)
			continue
		}
		params, _ := btn.Params.(map[string]string)
		if params["display_text"] != wantLabels[i] {
			t.Errorf("tombol %d display = %q, mau %q", i, params["display_text"], wantLabels[i])
		}
		if params["id"] != wantIDs[i] {
			t.Errorf("tombol %d id = %q, mau %q", i, params["id"], wantIDs[i])
		}
	}
	for _, bad := range []string{"", "id-aneh!"} {
		if got := spotifyCoverButtons(bad); len(got) != 0 {
			t.Errorf("id %q seharusnya tidak menghasilkan tombol, dapat %d", bad, len(got))
		}
	}
}

// TestShazamSpotifySearchURL memastikan query judul+artis ter-escape sebagai
// satu segmen path (spasi jadi %20, garis miring jadi %2F).
func TestShazamSpotifySearchURL(t *testing.T) {
	got := shazamSpotifySearchURL("AC/DC", "Back In Black")
	want := "https://open.spotify.com/search/AC%2FDC%20Back%20In%20Black"
	if got != want {
		t.Errorf("url = %q, mau %q", got, want)
	}
	if got := shazamSpotifySearchURL("", "  "); got != "" {
		t.Errorf("query kosong = %q, mau string kosong", got)
	}
}

// TestNativeFlowTapID memastikan id tombol terbaca dari jalur tap quick_reply
// (TemplateButtonReplyMessage) dan fallback InteractiveResponseMessage.
func TestNativeFlowTapID(t *testing.T) {
	const want = shazamTapPrefix + "4uLU6hMCjMI75M1A2tKUQC"

	evt := &events.Message{Message: &waE2E.Message{
		TemplateButtonReplyMessage: &waE2E.TemplateButtonReplyMessage{
			SelectedID: proto.String(want),
		},
	}}
	if id, ok := nativeFlowTapID(evt); !ok || id != want {
		t.Fatalf("tap quick_reply = (%q,%v), mau (%q,true)", id, ok, want)
	}

	evt = &events.Message{Message: &waE2E.Message{
		InteractiveResponseMessage: &waE2E.InteractiveResponseMessage{
			InteractiveResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage_{
				NativeFlowResponseMessage: &waE2E.InteractiveResponseMessage_NativeFlowResponseMessage{
					ParamsJSON: proto.String(`{"id":"` + want + `"}`),
				},
			},
		},
	}}
	if id, ok := nativeFlowTapID(evt); !ok || id != want {
		t.Fatalf("tap interactive = (%q,%v), mau (%q,true)", id, ok, want)
	}

	evt = &events.Message{Message: &waE2E.Message{
		TemplateButtonReplyMessage: &waE2E.TemplateButtonReplyMessage{
			SelectedID: proto.String("pdfmerge:gabung"),
		},
	}}
	if id, ok := nativeFlowTapID(evt); !ok || id != "pdfmerge:gabung" {
		t.Fatalf("tap lain = (%q,%v)", id, ok)
	}
}

// TestShazamOEmbedURL memastikan URL track Spotify dibungkus sebagai query
// oEmbed (track ID sudah aman, tapi tetap di-escape sebagai satu nilai query).
func TestShazamOEmbedURL(t *testing.T) {
	got := shazamOEmbedURL("4uLU6hMCjMI75M1A2tKUQC")
	want := "https://open.spotify.com/oembed?url=https%3A%2F%2Fopen.spotify.com%2Ftrack%2F4uLU6hMCjMI75M1A2tKUQC"
	if got != want {
		t.Errorf("url = %q, mau %q", got, want)
	}
}

// TestShazamFetchCoverTanpaSumber: tanpa URL cover dan tanpa track Spotify,
// fungsi harus langsung nil tanpa menyentuh jaringan (kartu tetap terkirim).
func TestShazamFetchCoverTanpaSumber(t *testing.T) {
	if got := shazamFetchCover(context.Background(), "  ", ""); got != nil {
		t.Errorf("tanpa sumber seharusnya nil, dapat %d byte", len(got))
	}
	if got := shazamFetchCover(context.Background(), "", "bukan id valid!"); got != nil {
		t.Errorf("track ID tidak valid seharusnya nil, dapat %d byte", len(got))
	}
}
