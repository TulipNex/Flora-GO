package plugins

import "testing"

func TestCompactLogText(t *testing.T) {
	if got := compactLogText("  halo\n\tdunia  ", 20); got != "halo dunia" {
		t.Fatalf("compactLogText merapikan spasi: %q", got)
	}
	if got := compactLogText("abcdefghij", 4); got != "abcd..." {
		t.Fatalf("compactLogText memotong: %q", got)
	}
	if got := compactLogText("halo", 4); got != "halo" {
		t.Fatalf("compactLogText tidak memotong teks pas: %q", got)
	}
}
