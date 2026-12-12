package bridgejob

import "testing"

func TestValidate(t *testing.T) {
	ok := []string{
		`{"chat":"120363@g.us","type":"text","text":"halo"}`,
		`{"chat":"6281@s.whatsapp.net","type":"media","media_kind":"image","url":"https://x/y.jpg"}`,
		`{"chat":"120363@g.us","type":"media","media_kind":"document","path":"/root/Flora-files/bridge-uploads/a.pdf"}`,
		`{"chat":"120363@g.us","type":"poll","question":"?","options":["a","b"]}`,
		`{"chat":"120363@g.us","type":"location","latitude":-6.2,"longitude":106.8}`,
		`{"chat":"6281@s.whatsapp.net","type":"live_location","latitude":-6.1754,"longitude":106.8272,"caption":"tes","accuracy":15,"speed":1.5,"degrees":90,"sequence":3}`,
		`{"chat":"6281@s.whatsapp.net","type":"live_location","latitude":-6.1754,"longitude":106.8272}`,
		`{"chat":"6281@s.whatsapp.net","type":"live_location","latitude":-6.1754,"longitude":106.8272,"duration_minutes":60,"update_interval_seconds":15}`,
		`{"chat":"120363@g.us","type":"contact","contact_name":"Mitra","contact_number":"+628123456789"}`,
		`{"chat":"120363@g.us","type":"react","target_id":"ABC","emoji":"🔥"}`,
		`{"chat":"123@lid","type":"raw","raw":{"conversation":"hi"}}`,
	}
	for _, s := range ok {
		if _, err := Parse([]byte(s)); err != nil {
			t.Errorf("Parse(%s) error: %v", s, err)
		}
	}
	bad := []string{
		`{"chat":"bukan-jid","type":"text","text":"halo"}`,
		`{"chat":"120363@g.us","type":"text","text":"  "}`,
		`{"chat":"120363@g.us","type":"media","media_kind":"image"}`,
		`{"chat":"120363@g.us","type":"media","media_kind":"image","url":"https://x","path":"/root/x"}`,
		`{"chat":"120363@g.us","type":"poll","question":"?","options":["a"]}`,
		`{"chat":"120363@g.us","type":"location","latitude":0,"longitude":0}`,
		`{"chat":"120363@g.us","type":"live_location","latitude":0,"longitude":0}`,
		`{"chat":"120363@g.us","type":"live_location","latitude":-6.2,"longitude":106.8,"degrees":400}`,
		`{"chat":"120363@g.us","type":"live_location","latitude":-6.2,"longitude":106.8,"accuracy":-1}`,
		`{"chat":"120363@g.us","type":"live_location","latitude":-6.2,"longitude":106.8,"sequence":-2}`,
		`{"chat":"120363@g.us","type":"live_location","latitude":-6.2,"longitude":106.8,"duration_minutes":481}`,
		`{"chat":"120363@g.us","type":"live_location","latitude":-6.2,"longitude":106.8,"duration_minutes":-5}`,
		`{"chat":"120363@g.us","type":"live_location","latitude":-6.2,"longitude":106.8,"update_interval_seconds":5}`,
		`{"chat":"120363@g.us","type":"live_location","latitude":-6.2,"longitude":106.8,"update_interval_seconds":301}`,
		`{"chat":"120363@g.us","type":"contact","contact_name":"X","contact_number":"abc"}`,
		`{"chat":"120363@g.us","type":"react","emoji":"🔥"}`,
		`{"chat":"120363@g.us","type":"aneh"}`,
		`bukan json`,
	}
	for _, s := range bad {
		if _, err := Parse([]byte(s)); err == nil {
			t.Errorf("Parse(%s) harusnya error", s)
		}
	}
}

func TestLiveLocationDefaults(t *testing.T) {
	p, err := Parse([]byte(`{"chat":"6281@s.whatsapp.net","type":"live_location","latitude":-6.2,"longitude":106.8}`))
	if err != nil {
		t.Fatal(err)
	}
	if p.LiveDurationMinutes() != 15 || p.LiveUpdateIntervalSeconds() != 30 {
		t.Fatalf("default sesi salah: %d menit / %d detik", p.LiveDurationMinutes(), p.LiveUpdateIntervalSeconds())
	}
	p2, err := Parse([]byte(`{"chat":"6281@s.whatsapp.net","type":"live_location","latitude":-6.2,"longitude":106.8,"duration_minutes":480,"update_interval_seconds":10}`))
	if err != nil {
		t.Fatal(err)
	}
	if p2.LiveDurationMinutes() != 480 || p2.LiveUpdateIntervalSeconds() != 10 {
		t.Fatalf("sesi eksplisit salah: %d / %d", p2.LiveDurationMinutes(), p2.LiveUpdateIntervalSeconds())
	}
}
