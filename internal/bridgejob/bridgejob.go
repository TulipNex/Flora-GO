// Package bridgejob mendefinisikan payload job kirim jembatan Flora↔Florian:
// Flora (lewat helper cmd/flora-bridge) menulis job JSON ke tabel bridge_jobs,
// Florian (plugins/bridge.go) mengeksekusinya. Paket ini hanya berisi tipe +
// validasi, dipakai bersama helper dan bot supaya skema payload tidak drift.
package bridgejob

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Tipe job yang didukung fase 1.
const (
	TypeText         = "text"
	TypeMedia        = "media"
	TypePlayground   = "playground"
	TypeRaw          = "raw"
	TypePoll         = "poll"
	TypeLocation     = "location"
	TypeLiveLocation = "live_location"
	TypeContact      = "contact"
	TypeReact        = "react"
)

// Payload adalah satu job kirim. Field yang relevan tergantung Type;
// field lain diabaikan. Chat adalah JID tujuan lengkap
// (mis. "120363...@g.us", "628...@s.whatsapp.net", "...@lid").
type Payload struct {
	Chat string `json:"chat"`
	Type string `json:"type"`

	// text
	Text     string   `json:"text,omitempty"`
	QuoteID  string   `json:"quote_id,omitempty"` // ID pesan arsip yang di-quote (opsional)
	Mentions []string `json:"mentions,omitempty"` // JID yang di-mention; teks wajib memuat "@<user>"

	// media: tepat satu dari URL / Path. Path absolut di VPS; file upload
	// Flora tinggal di /root/Flora-files/bridge-uploads/.
	MediaKind string `json:"media_kind,omitempty"` // image|video|audio|document|sticker
	URL       string `json:"url,omitempty"`
	Path      string `json:"path,omitempty"`
	Caption   string `json:"caption,omitempty"`
	FileName  string `json:"file_name,omitempty"`
	Mimetype  string `json:"mimetype,omitempty"`
	PTT       bool   `json:"ptt,omitempty"` // audio sebagai voice note

	// playground: script "#playground ..." (renderer .send).
	Script string `json:"script,omitempty"`
	// raw: JSON waE2E.Message format .insp, disanitasi seperti .run.
	Raw json.RawMessage `json:"raw,omitempty"`

	// poll
	Question   string   `json:"question,omitempty"`
	Options    []string `json:"options,omitempty"`
	Selectable int      `json:"selectable,omitempty"` // <=1: pilih satu; >1: maks pilihan

	// location + live_location (Caption dipakai media & live_location)
	Latitude  float64 `json:"latitude,omitempty"`
	Longitude float64 `json:"longitude,omitempty"`
	Name      string  `json:"name,omitempty"`
	Address   string  `json:"address,omitempty"`

	// live_location saja; nol = default (accuracy 10 m, sequence awal 1,
	// durasi sesi 15 menit, update tiap 30 detik). Live location adalah
	// SESI: pesan awal + update berkala (sequence naik, timeOffset =
	// detik berlalu). Sekali kirim tanpa update langsung tampil
	// kedaluwarsa di klien penerima (terbukti 2026-12-12), jadi payload
	// lama tanpa field durasi pun kini otomatis menjadi sesi default.
	Accuracy              float64 `json:"accuracy,omitempty"`                // meter
	Speed                 float64 `json:"speed,omitempty"`                   // m/s
	Degrees               float64 `json:"degrees,omitempty"`                 // arah 0..360 dari utara magnetik
	Sequence              int64   `json:"sequence,omitempty"`                // sequence awal sesi
	DurationMinutes       int     `json:"duration_minutes,omitempty"`        // 0 = 15; maks 480 (8 jam, pilihan terlama WhatsApp)
	UpdateIntervalSeconds int     `json:"update_interval_seconds,omitempty"` // 0 = 30; 10..300

	// contact
	ContactName   string `json:"contact_name,omitempty"`
	ContactNumber string `json:"contact_number,omitempty"` // digit saja, mis. 628123456789

	// react
	TargetID     string `json:"target_id,omitempty"`     // ID pesan yang direaksi
	TargetSender string `json:"target_sender,omitempty"` // JID pengirim pesan target (opsional bila ada di arsip)
	Emoji        string `json:"emoji,omitempty"`         // kosong = hapus reaksi
}

// ValidChatJID memeriksa bentuk JID tujuan yang diterima bridge.
// Semua chat Florian boleh jadi target (keputusan owner, tanpa allowlist),
// tapi bentuknya tetap divalidasi supaya job sampah gagal cepat.
func ValidChatJID(chat string) bool {
	at := strings.LastIndex(chat, "@")
	if at <= 0 || at == len(chat)-1 {
		return false
	}
	user, server := chat[:at], chat[at+1:]
	if strings.ContainsAny(user, " \t\n") {
		return false
	}
	switch server {
	case "g.us", "s.whatsapp.net", "lid":
		return true
	}
	return false
}

// Validate memeriksa payload sebelum di-enqueue (helper) dan sebelum
// dieksekusi (bot). Error berbahasa Indonesia, siap ditampilkan ke Flora.
func (p *Payload) Validate() error {
	if p == nil {
		return fmt.Errorf("payload kosong")
	}
	if !ValidChatJID(p.Chat) {
		return fmt.Errorf("chat %q bukan JID valid (pakai ...@g.us, ...@s.whatsapp.net, atau ...@lid)", p.Chat)
	}
	switch p.Type {
	case TypeText:
		if strings.TrimSpace(p.Text) == "" {
			return fmt.Errorf("job text: field text kosong")
		}
	case TypeMedia:
		switch p.MediaKind {
		case "image", "video", "audio", "document", "sticker":
		default:
			return fmt.Errorf("job media: media_kind %q tidak dikenal", p.MediaKind)
		}
		if (p.URL == "") == (p.Path == "") {
			return fmt.Errorf("job media: isi tepat satu dari url / path")
		}
		if p.URL != "" && !strings.HasPrefix(p.URL, "http://") && !strings.HasPrefix(p.URL, "https://") {
			return fmt.Errorf("job media: url harus http(s)")
		}
	case TypePlayground:
		if strings.TrimSpace(p.Script) == "" {
			return fmt.Errorf("job playground: field script kosong")
		}
	case TypeRaw:
		if len(p.Raw) == 0 || !json.Valid(p.Raw) {
			return fmt.Errorf("job raw: field raw harus JSON waE2E.Message valid")
		}
	case TypePoll:
		if strings.TrimSpace(p.Question) == "" {
			return fmt.Errorf("job poll: question kosong")
		}
		if len(p.Options) < 2 || len(p.Options) > 12 {
			return fmt.Errorf("job poll: options harus 2..12, dapat %d", len(p.Options))
		}
		for _, o := range p.Options {
			if strings.TrimSpace(o) == "" {
				return fmt.Errorf("job poll: ada opsi kosong")
			}
		}
	case TypeLocation, TypeLiveLocation:
		if p.Latitude < -90 || p.Latitude > 90 || p.Longitude < -180 || p.Longitude > 180 {
			return fmt.Errorf("job %s: koordinat di luar jangkauan", p.Type)
		}
		if p.Latitude == 0 && p.Longitude == 0 {
			return fmt.Errorf("job %s: latitude/longitude kosong", p.Type)
		}
		if p.Type == TypeLiveLocation {
			if p.Accuracy < 0 || p.Accuracy > 100000 {
				return fmt.Errorf("job live_location: accuracy harus 0..100000 meter")
			}
			if p.Speed < 0 {
				return fmt.Errorf("job live_location: speed tidak boleh negatif")
			}
			if p.Degrees < 0 || p.Degrees > 360 {
				return fmt.Errorf("job live_location: degrees harus 0..360")
			}
			if p.Sequence < 0 {
				return fmt.Errorf("job live_location: sequence tidak boleh negatif")
			}
			if p.DurationMinutes < 0 || p.DurationMinutes > 480 {
				return fmt.Errorf("job live_location: duration_minutes harus 0..480 (0 = default 15)")
			}
			if p.UpdateIntervalSeconds != 0 && (p.UpdateIntervalSeconds < 10 || p.UpdateIntervalSeconds > 300) {
				return fmt.Errorf("job live_location: update_interval_seconds harus 10..300 (0 = default 30)")
			}
		}
	case TypeContact:
		if strings.TrimSpace(p.ContactName) == "" {
			return fmt.Errorf("job contact: contact_name kosong")
		}
		num := strings.TrimPrefix(strings.TrimSpace(p.ContactNumber), "+")
		if len(num) < 7 {
			return fmt.Errorf("job contact: contact_number terlalu pendek")
		}
		for _, r := range num {
			if r < '0' || r > '9' {
				return fmt.Errorf("job contact: contact_number harus digit saja")
			}
		}
	case TypeReact:
		if strings.TrimSpace(p.TargetID) == "" {
			return fmt.Errorf("job react: target_id kosong")
		}
	default:
		return fmt.Errorf("type %q tidak dikenal", p.Type)
	}
	return nil
}

// LiveDurationMinutes: durasi sesi live location efektif (default 15).
func (p *Payload) LiveDurationMinutes() int {
	if p.DurationMinutes <= 0 {
		return 15
	}
	return p.DurationMinutes
}

// LiveUpdateIntervalSeconds: jeda update sesi efektif (default 30).
func (p *Payload) LiveUpdateIntervalSeconds() int {
	if p.UpdateIntervalSeconds <= 0 {
		return 30
	}
	return p.UpdateIntervalSeconds
}

// Parse men-decode + memvalidasi payload JSON.
func Parse(raw []byte) (*Payload, error) {
	var p Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("payload bukan JSON valid: %w", err)
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &p, nil
}
