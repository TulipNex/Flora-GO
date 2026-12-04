package logfmt

import "testing"

func TestIsBenignLibraryNoise(t *testing.T) {
	benign := "Node handling took 9.78279847s for <message from=\"1@lid\" id=\"A5\">...</message>"
	if !isBenignLibraryNoise(benign) {
		t.Fatal("peringatan Node handling harus dianggap noise")
	}
	for _, text := range []string{
		"Failed to handle node: connection closed",
		"Successfully authenticated",
		"Node handling",
	} {
		if isBenignLibraryNoise(text) {
			t.Fatalf("%q tidak boleh dibuang", text)
		}
	}
}
