package external

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// Halaman utama spotisaver disederhanakan: yang penting bentuk config wire
// (objek induk memakai kutip tunggal, `wire` JSON murni) dan user_ip.
const spotisaverHTMLFixture = `<html><body>
<script>
const siteVerificationConfig = { requiresVerification: false, siteKey: "0x4AAAAAACt1i_1E6xTPsgts" };
const user_ip = '180.245.115.121';
const playlistRequestSignature = { enabled: true, endpoint: '/api/get_signature.php', tokenEndpoint: '/api/get_request_token.php', requestToken: "abc123", wire: {"token_param":"k7bb2d2e48a","ctx_param":"c8a7d979412","action_param":"a82e2861ed7","sig_header":"X-S487F1444","exp_header":"X-EC0A271AA","actions":{"get_playlist":"x25c7479b7d","download_track":"x3952847b0a","download_playlist":"x5695208dd9"}}};
</script></body></html>`

func TestSpotisaverParseWire(t *testing.T) {
	w, err := spotisaverParseWire(spotisaverHTMLFixture)
	if err != nil {
		t.Fatalf("parse wire: %v", err)
	}
	if w.TokenParam != "k7bb2d2e48a" || w.CtxParam != "c8a7d979412" || w.ActionParam != "a82e2861ed7" {
		t.Errorf("param wire salah: %+v", w)
	}
	if w.SigHeader != "X-S487F1444" || w.ExpHeader != "X-EC0A271AA" {
		t.Errorf("header wire salah: %+v", w)
	}
	if w.Actions["get_playlist"] != "x25c7479b7d" || w.Actions["download_track"] != "x3952847b0a" {
		t.Errorf("aksi wire salah: %+v", w.Actions)
	}
}

func TestSpotisaverParseWireRejectsMissingConfig(t *testing.T) {
	if _, err := spotisaverParseWire("<html>Just a moment</html>"); err == nil {
		t.Fatal("harus error saat config tidak ada")
	}
}

func TestSpotisaverJSONObjectHandlesBracesInStrings(t *testing.T) {
	got, ok := spotisaverJSONObject(`x = {"a":"}{","b":{"c":1}} tail`, 3)
	if !ok {
		t.Fatal("objek tidak terbaca")
	}
	if got != `{"a":"}{","b":{"c":1}}` {
		t.Fatalf("objek salah: %q", got)
	}
}

// Signature harus persis sama dengan yang dikirim halaman (urutan field ikut
// karena konteks di-base64 apa adanya).
func TestSpotisaverContextEncoding(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want string
	}{
		{
			name: "playlist",
			in:   spotisaverPlaylistCtx{URL: "https://open.spotify.com/track/abc", Lang: "en"},
			want: `{"url":"https://open.spotify.com/track/abc","lang":"en"}`,
		},
		{
			name: "download",
			in:   spotisaverDownloadCtx{ID: "abc", Name: "Song", DurationMS: "213645", Lang: "en"},
			want: `{"id":"abc","name":"Song","duration_ms":"213645","lang":"en"}`,
		},
	}
	for _, tc := range cases {
		raw, err := json.Marshal(tc.in)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if string(raw) != tc.want {
			t.Errorf("%s: dapat %s, mau %s", tc.name, raw, tc.want)
		}
	}
}

// TestSpotisaverSmoke adalah uji LIVE (butuh jaringan): SPOTISAVER_SMOKE=1
// go test ./internal/external/ -run TestSpotisaverSmoke -v
func TestSpotisaverSmoke(t *testing.T) {
	if strings.TrimSpace(os.Getenv("SPOTISAVER_SMOKE")) == "" {
		t.Skip("set SPOTISAVER_SMOKE=1 untuk uji live spotisaver")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Second)
	defer cancel()

	res, err := spotisaverFetch(ctx, "https://open.spotify.com/track/5J4ZkQpzMUFojo1CtAZYpn")
	if err != nil {
		t.Fatalf("spotisaverFetch: %v", err)
	}
	if res.Title == "" || res.Author == "" {
		t.Errorf("metadata kosong: %+v", res)
	}
	if len(res.Items) != 1 || res.Items[0].Kind != KindAudio {
		t.Fatalf("item tidak valid: %+v", res.Items)
	}
	t.Logf("judul=%q artis=%q durasi=%ds thumb=%q", res.Title, res.Author, res.Duration, res.Items[0].Thumb)

	// Rantai penuh harus memilih spotisaver sebagai sumber pertama.
	chain, err := fetchSpotifyChain(ctx, "https://open.spotify.com/track/5J4ZkQpzMUFojo1CtAZYpn")
	if err != nil {
		t.Fatalf("fetchSpotifyChain: %v", err)
	}
	if chain.Source != "spotisaver" {
		t.Errorf("sumber rantai = %q, mau spotisaver", chain.Source)
	}
}
