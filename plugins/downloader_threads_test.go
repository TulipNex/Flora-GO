package plugins

import (
	"strings"
	"testing"
)

// TestMatchDlPlatformThreads memastikan host Threads (dan subdomainnya) dikenali
// sebagai platform "threads", sementara domain mirip yang bukan Threads ditolak.
func TestMatchDlPlatformThreads(t *testing.T) {
	cases := []struct {
		host string
		want string
	}{
		{"threads.com", "threads"},
		{"www.threads.com", "threads"},
		{"threads.net", "threads"},
		{"www.threads.net", "threads"},
		{"m.threads.net", "threads"},
		{"notthreads.com", ""},
		{"threads.com.evil.example", ""},
	}

	for _, c := range cases {
		got := ""
		if p := matchDlPlatform(c.host); p != nil {
			got = p.command
		}
		if got != c.want {
			t.Errorf("matchDlPlatform(%q) = %q, mau %q", c.host, got, c.want)
		}
	}
}

// TestThreadsPlatformMetadata memastikan judul bantuan dan contoh URL Threads
// terisi (bukan fallback kapitalisasi otomatis).
func TestThreadsPlatformMetadata(t *testing.T) {
	if got := dlPlatformTitle("threads"); got != "Threads" {
		t.Errorf("dlPlatformTitle(threads) = %q, mau %q", got, "Threads")
	}

	help := dlHelp(dlPlatform{
		command: "threads",
		hosts:   []string{"threads.com", "threads.net"},
	})
	for _, want := range []string{"Threads", ".threads <url>", "https://www.threads.com/@user/post/123"} {
		if !strings.Contains(help, want) {
			t.Errorf("dlHelp(threads) tidak memuat %q:\n%s", want, help)
		}
	}
}

// TestFirstSupportedURLThreads memastikan link Threads pada teks bebas terdeteksi
// oleh jalur autodownload (link pertama yang didukung menang).
func TestFirstSupportedURLThreads(t *testing.T) {
	text := "coba lihat https://www.threads.net/@user/post/abc123?x=1 keren kan"
	raw, p := firstSupportedURL(text)
	if p == nil || p.command != "threads" {
		t.Fatalf("firstSupportedURL tidak mendeteksi Threads: raw=%q platform=%v", raw, p)
	}
	if raw != "https://www.threads.net/@user/post/abc123?x=1" {
		t.Errorf("raw = %q, mau %q", raw, "https://www.threads.net/@user/post/abc123?x=1")
	}
}
