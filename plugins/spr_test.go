package plugins

import (
	"context"
	"fmt"
	"testing"

	"github.com/polymorfa/hypermeow/proto/waE2E"
	"github.com/polymorfa/hypermeow/types"
	"github.com/polymorfa/hypermeow/types/events"
	"google.golang.org/protobuf/proto"

	"wabot-go/internal/store"
)

func TestParseSPRBasic(t *testing.T) {
	p := parseSPRArgs("@12345 halo dunia")
	if p.isDebug || p.hasInclude || p.hasExclude || p.hasDecoy {
		t.Fatalf("flag tak terduga: %+v", p)
	}
	if len(p.includes) != 1 || p.includes[0] != "@12345" {
		t.Fatalf("includes salah: %+v", p)
	}
	if p.message != "halo dunia" {
		t.Fatalf("pesan salah: %q", p.message)
	}
}

func TestParseSPRDecoy(t *testing.T) {
	p := parseSPRArgs("@12345 pesan asli | pesan decoy")
	if !p.hasDecoy {
		t.Fatalf("decoy tak terdeteksi: %+v", p)
	}
	if p.message != "pesan asli" || p.decoy != "pesan decoy" {
		t.Fatalf("split decoy salah: %q | %q", p.message, p.decoy)
	}
}

func TestParseSPRDecoyFirstPipeOnly(t *testing.T) {
	p := parseSPRArgs("@a x | y | z")
	if !p.hasDecoy || p.message != "x" || p.decoy != "y | z" {
		t.Fatalf("split harus di | pertama: %+v", p)
	}
}

func TestParseSPRIncludeExclude(t *testing.T) {
	p := parseSPRArgs("-i @t1 @t2 halo")
	if !p.hasInclude || p.hasExclude {
		t.Fatalf("flag salah: %+v", p)
	}
	if len(p.includes) != 2 || p.message != "halo" {
		t.Fatalf("parse -i salah: %+v", p)
	}

	p = parseSPRArgs("-e @ex1 @ex2 halo semua")
	if !p.hasExclude || p.hasInclude || len(p.excludes) != 2 || p.message != "halo semua" {
		t.Fatalf("parse -e salah: %+v", p)
	}

	p = parseSPRArgs("-i @t1 -e @ex1 halo")
	if !p.hasInclude || !p.hasExclude {
		t.Fatalf("flag kombinasi salah: %+v", p)
	}
	if len(p.includes) != 1 || p.includes[0] != "@t1" || len(p.excludes) != 1 || p.excludes[0] != "@ex1" || p.message != "halo" {
		t.Fatalf("parse kombinasi salah: %+v", p)
	}
}

func TestParseSPRMeAndNumbers(t *testing.T) {
	p := parseSPRArgs("-i @me 6281234567890 halo")
	if len(p.includes) != 2 || p.includes[0] != "@me" || p.includes[1] != "6281234567890" {
		t.Fatalf("parse @me/nomor salah: %+v", p)
	}
}

func TestParseSPRReplyOnly(t *testing.T) {
	p := parseSPRArgs("halo ini reply")
	if !p.quotedOnly || len(p.includes) != 0 || p.message != "halo ini reply" {
		t.Fatalf("mode reply salah: %+v", p)
	}
}

func TestParseSPRDebug(t *testing.T) {
	if p := parseSPRArgs("debug"); !p.isDebug {
		t.Fatalf("debug tak terdeteksi: %+v", p)
	}
	if p := parseSPRArgs("DEBUG"); !p.isDebug {
		t.Fatalf("debug case-insensitive gagal: %+v", p)
	}
	if p := parseSPRArgs("debug x"); p.isDebug {
		t.Fatalf("debug dengan pesan tak boleh jadi debug: %+v", p)
	}
}

func TestParseSPRMultilinePreserved(t *testing.T) {
	p := parseSPRArgs("@a baris1\nbaris2  spasi-ganda")
	if p.message != "baris1\nbaris2  spasi-ganda" {
		t.Fatalf("whitespace pesan rusak: %q", p.message)
	}
}

func TestSprIsTargetToken(t *testing.T) {
	yes := []string{"@123", "@me", "62812345678", "+62812345678", "123@lid", "123@s.whatsapp.net"}
	for _, tok := range yes {
		if !sprIsTargetToken(tok) {
			t.Fatalf("%q harusnya target", tok)
		}
	}
	no := []string{"halo", "halo|decoy", "1000", "-i", ""}
	for _, tok := range no {
		if sprIsTargetToken(tok) {
			t.Fatalf("%q tak boleh jadi target", tok)
		}
	}
}

func sprTestEntry() (*sprEntry, types.JID, types.JID) {
	target := types.NewJID("333333333333333", types.HiddenUserServer)
	other := types.NewJID("111111111111111", types.HiddenUserServer)
	e := &sprEntry{
		targets:  sprRememberTargetUsers(nil, []types.JID{target}),
		original: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("asli")}},
		decoy:    &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("decoy")}},
		hasDecoy: true,
	}
	return e, target, other
}

func TestSprRetryNonTargetGetsDecoyWithoutSKDM(t *testing.T) {
	chat := types.NewJID("120363000000000000", types.GroupServer)
	e, _, other := sprTestEntry()
	id := types.MessageID("TESTMSG001")
	sprMu.Lock()
	sprEntries[sprKey(chat, id)] = e
	sprMu.Unlock()
	defer func() {
		sprMu.Lock()
		delete(sprEntries, sprKey(chat, id))
		sprMu.Unlock()
	}()

	msg := &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("asli")},
		SenderKeyDistributionMessage: &waE2E.SenderKeyDistributionMessage{
			GroupID: proto.String(chat.String()),
		},
	}
	receipt := &events.Receipt{MessageSource: types.MessageSource{Chat: chat, Sender: other, IsGroup: true}}
	done, allow := sprHandleRetry(receipt, id, msg)
	if !done || !allow {
		t.Fatalf("harus ditangani + diizinkan, dapat done=%v allow=%v", done, allow)
	}
	if got := msg.GetExtendedTextMessage().GetText(); got != "decoy" {
		t.Fatalf("non-target harus terima decoy, dapat %q", got)
	}
	if msg.SenderKeyDistributionMessage != nil {
		t.Fatalf("SKDM harus dicabut dari jawaban decoy (kalau tidak, penerima bisa dekripsi bubble asli)")
	}
}

func TestSprRetryTargetKeepsOriginalWithSKDM(t *testing.T) {
	chat := types.NewJID("120363000000000000", types.GroupServer)
	e, target, _ := sprTestEntry()
	id := types.MessageID("TESTMSG002")
	sprMu.Lock()
	sprEntries[sprKey(chat, id)] = e
	sprMu.Unlock()
	defer func() {
		sprMu.Lock()
		delete(sprEntries, sprKey(chat, id))
		sprMu.Unlock()
	}()

	msg := &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("asli")},
		SenderKeyDistributionMessage: &waE2E.SenderKeyDistributionMessage{
			GroupID: proto.String(chat.String()),
		},
	}
	receipt := &events.Receipt{MessageSource: types.MessageSource{Chat: chat, Sender: target, IsGroup: true}}
	done, allow := sprHandleRetry(receipt, id, msg)
	if !done || !allow {
		t.Fatalf("harus ditangani + diizinkan, dapat done=%v allow=%v", done, allow)
	}
	if got := msg.GetExtendedTextMessage().GetText(); got != "asli" {
		t.Fatalf("target harus terima isi asli, dapat %q", got)
	}
	if msg.SenderKeyDistributionMessage == nil {
		t.Fatalf("SKDM harus dipertahankan untuk target")
	}
}

func TestSprRetryUnknownMessageIgnored(t *testing.T) {
	chat := types.NewJID("120363000000000000", types.GroupServer)
	msg := &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("x")}}
	receipt := &events.Receipt{MessageSource: types.MessageSource{Chat: chat, Sender: types.NewJID("1", types.HiddenUserServer)}}
	done, _ := sprHandleRetry(receipt, types.MessageID("BUKAN-SPR"), msg)
	if done {
		t.Fatalf("pesan non-SPR tidak boleh disentuh")
	}
	if got := msg.GetExtendedTextMessage().GetText(); got != "x" {
		t.Fatalf("pesan non-SPR berubah: %q", got)
	}
}

func TestSprRetryNonTargetNoDecoyRejected(t *testing.T) {
	chat := types.NewJID("120363000000000000", types.GroupServer)
	e, _, other := sprTestEntry()
	e.hasDecoy = false
	e.decoy = nil
	id := types.MessageID("TESTMSG003")
	sprMu.Lock()
	sprEntries[sprKey(chat, id)] = e
	sprMu.Unlock()
	defer func() {
		sprMu.Lock()
		delete(sprEntries, sprKey(chat, id))
		sprMu.Unlock()
	}()

	msg := &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("asli")},
		SenderKeyDistributionMessage: &waE2E.SenderKeyDistributionMessage{
			GroupID: proto.String(chat.String()),
		},
	}
	receipt := &events.Receipt{MessageSource: types.MessageSource{Chat: chat, Sender: other, IsGroup: true}}
	done, allow := sprHandleRetry(receipt, id, msg)
	if !done || allow {
		t.Fatalf("retry non-target tanpa decoy harus ditolak, dapat done=%v allow=%v", done, allow)
	}
	if got := msg.GetExtendedTextMessage().GetText(); got != "asli" {
		t.Fatalf("cache untuk target jangan sampai kotor: %q", got)
	}
	if msg.SenderKeyDistributionMessage == nil {
		t.Fatalf("SKDM jangan sampai tercabut saat penolakan")
	}
}

// --- resolver batch (spr_args.go) ---

// sprTestGroupInfo membangun grup uji: Alice mode LID (PN tersembunyi),
// Bob mode PN, Carol LID+PN terlihat, Dave + Eve mode LID (PN hanya di DB).
func sprTestGroupInfo() *types.GroupInfo {
	return &types.GroupInfo{
		JID: types.NewJID("120", types.GroupServer),
		Participants: []types.GroupParticipant{
			{JID: types.NewJID("111", types.HiddenUserServer), LID: types.NewJID("111", types.HiddenUserServer)},
			{JID: types.NewJID("6281", types.DefaultUserServer), PhoneNumber: types.NewJID("6281", types.DefaultUserServer)},
			{JID: types.NewJID("222", types.HiddenUserServer), LID: types.NewJID("222", types.HiddenUserServer), PhoneNumber: types.NewJID("6282", types.DefaultUserServer)},
			{JID: types.NewJID("333", types.HiddenUserServer), LID: types.NewJID("333", types.HiddenUserServer)},
			{JID: types.NewJID("444", types.HiddenUserServer), LID: types.NewJID("444", types.HiddenUserServer)},
		},
	}
}

// sprTestResolver membuat resolver dengan lookup DB palsu: 6283 ketemu di
// group_members (LID 333), 6284 ketemu di users (LID 444).
func sprTestResolver(info *types.GroupInfo) *sprResolver {
	r := newSPRResolver(info)
	r.lookupMembers = func(ctx context.Context, chatJID string, toks []string) (map[string]*store.GroupMember, error) {
		return map[string]*store.GroupMember{"6283": {LID: "333"}}, nil
	}
	r.lookupUsers = func(ctx context.Context, pns []string) (map[string]*store.UserRecord, error) {
		return map[string]*store.UserRecord{"6284": {LID: "444"}}, nil
	}
	return r
}

func TestSPRResolverBatch(t *testing.T) {
	info := sprTestGroupInfo()
	memberCalls, userCalls := 0, 0
	var memberTokens, userTokens []string
	r := newSPRResolver(info)
	r.lookupMembers = func(ctx context.Context, chatJID string, toks []string) (map[string]*store.GroupMember, error) {
		memberCalls++
		memberTokens = toks
		return map[string]*store.GroupMember{"6283": {LID: "333"}}, nil
	}
	r.lookupUsers = func(ctx context.Context, pns []string) (map[string]*store.UserRecord, error) {
		userCalls++
		userTokens = pns
		return map[string]*store.UserRecord{"6284": {LID: "444"}}, nil
	}
	// Langsung ketemu di peta (tanpa DB).
	if c, ok := r.canonical(types.NewJID("111", types.HiddenUserServer)); !ok || c.User != "111" {
		t.Fatalf("111 langsung: %v %v", c, ok)
	}
	if c, ok := r.canonical(types.NewJID("6282", types.DefaultUserServer)); !ok || c.User != "222" {
		t.Fatalf("6282 via PN Carol: %v %v", c, ok)
	}
	// Pending: 6283 (group_members), 6284 (users), 6285 (tidak ada).
	for _, tok := range []string{"6283", "6284", "6285"} {
		if _, ok := r.canonical(types.NewJID(tok, types.DefaultUserServer)); ok {
			t.Fatalf("%s seharusnya pending", tok)
		}
	}
	r.resolvePending()
	// Batch: tepat 1 panggilan tiap lookup.
	if memberCalls != 1 || userCalls != 1 {
		t.Fatalf("lookup harus 1x tiap jenis, dapat members=%d users=%d", memberCalls, userCalls)
	}
	if len(memberTokens) != 3 {
		t.Fatalf("lookupMembers harus terima 3 token, dapat %v", memberTokens)
	}
	if len(userTokens) != 2 {
		t.Fatalf("lookupUsers harus terima 2 token sisa (6284, 6285), dapat %v", userTokens)
	}
	if c, ok := r.canonical(types.NewJID("6283", types.DefaultUserServer)); !ok || c.User != "333" {
		t.Fatalf("6283 via group_members: %v %v", c, ok)
	}
	if c, ok := r.canonical(types.NewJID("6284", types.DefaultUserServer)); !ok || c.User != "444" {
		t.Fatalf("6284 via users: %v %v", c, ok)
	}
	if _, ok := r.canonical(types.NewJID("6285", types.DefaultUserServer)); ok {
		t.Fatalf("6285 seharusnya tetap tidak ketemu")
	}
	// resolvePending kedua tidak memanggil lookup lagi (pending sudah kosong).
	r.resolvePending()
	if memberCalls != 1 || userCalls != 1 {
		t.Fatalf("resolve kedua harus no-op, dapat members=%d users=%d", memberCalls, userCalls)
	}
}

func TestSPRBuildTargetsBatch(t *testing.T) {
	info := sprTestGroupInfo()
	r := sprTestResolver(info)
	includes := []types.JID{
		types.NewJID("111", types.HiddenUserServer),   // Alice langsung
		types.NewJID("6283", types.DefaultUserServer), // Dave via group_members
		types.NewJID("6283", types.DefaultUserServer), // duplikat
		types.NewJID("6284", types.DefaultUserServer), // Eve via users
		types.NewJID("6289", types.DefaultUserServer), // bukan member
	}
	targets, skipped := sprBuildTargetsWithResolver(nil, info, sprParsed{}, includes, nil, r)
	if len(targets) != 3 {
		t.Fatalf("target harus 3 (Alice, Dave, Eve), dapat %v", targets)
	}
	if targets[0].User != "111" || targets[1].User != "333" || targets[2].User != "444" {
		t.Fatalf("urutan/isi target salah: %v", targets)
	}
	if skipped != 2 { // 1 duplikat + 1 bukan member
		t.Fatalf("skipped harus 2, dapat %d", skipped)
	}
	// Exclude di basis semua member: Dave (bentuk PN) tetap ter-exclude
	// walau PN-nya tersembunyi di participant.
	targets2, skipped2 := sprBuildTargetsWithResolver(nil, info, sprParsed{hasExclude: true}, nil,
		[]types.JID{types.NewJID("6283", types.DefaultUserServer)}, sprTestResolver(info))
	if len(targets2) != 4 {
		t.Fatalf("basis semua member minus Dave harus 4, dapat %v", targets2)
	}
	for _, tg := range targets2 {
		if tg.User == "333" {
			t.Fatalf("Dave seharusnya ter-exclude: %v", targets2)
		}
	}
	if skipped2 != 0 { // excluded tidak dihitung sebagai skipped (perilaku lama)
		t.Fatalf("skipped exclude harus 0, dapat %d", skipped2)
	}
}

// --- chunking + -all (v12.6.17) ---

func TestSPRChunkTargets(t *testing.T) {
	mk := func(n int) []types.JID {
		out := make([]types.JID, n)
		for i := range out {
			out[i] = types.NewJID(fmt.Sprintf("%d", 1000000+i), types.HiddenUserServer)
		}
		return out
	}
	if got := sprChunkTargets(nil, sprMaxTargets); len(got) != 0 {
		t.Fatalf("kosong harus 0 chunk, dapat %d", len(got))
	}
	if got := sprChunkTargets(mk(1), sprMaxTargets); len(got) != 1 || len(got[0]) != 1 {
		t.Fatalf("1 target harus 1 chunk, dapat %v", got)
	}
	if got := sprChunkTargets(mk(300), sprMaxTargets); len(got) != 1 || len(got[0]) != 300 {
		t.Fatalf("300 target harus 1 chunk penuh, dapat %d chunk", len(got))
	}
	got := sprChunkTargets(mk(301), sprMaxTargets)
	if len(got) != 2 || len(got[0]) != 300 || len(got[1]) != 1 {
		t.Fatalf("301 target harus 300+1, dapat %v", []int{len(got[0]), len(got[1])})
	}
	got = sprChunkTargets(mk(1000), sprMaxTargets)
	if len(got) != 4 {
		t.Fatalf("1000 target harus 4 chunk, dapat %d", len(got))
	}
	for i, want := range []int{300, 300, 300, 100} {
		if len(got[i]) != want {
			t.Fatalf("chunk %d harus %d, dapat %d", i, want, len(got[i]))
		}
	}
	// Urutan dipertahankan lintas chunk.
	if got[3][0].User != "1000900" || got[3][99].User != "1000999" {
		t.Fatalf("urutan chunk terakhir salah: %v .. %v", got[3][0], got[3][99])
	}
	// size <= 0 → satu chunk utuh.
	if got := sprChunkTargets(mk(5), 0); len(got) != 1 || len(got[0]) != 5 {
		t.Fatalf("size 0 harus 1 chunk utuh, dapat %v", got)
	}
}

func TestParseSPRAll(t *testing.T) {
	p := parseSPRArgs("-all halo semua")
	if !p.hasAll || p.hasInclude || p.hasExclude || p.quotedOnly {
		t.Fatalf("flag -all salah: %+v", p)
	}
	if len(p.includes) != 0 || p.message != "halo semua" {
		t.Fatalf("parse -all salah: %+v", p)
	}

	p = parseSPRArgs("-all -e @ex1 halo")
	if !p.hasAll || !p.hasExclude || len(p.excludes) != 1 || p.excludes[0] != "@ex1" || p.message != "halo" {
		t.Fatalf("parse -all + -e salah: %+v", p)
	}

	// -all di akhir pesan juga dikenali.
	p = parseSPRArgs("halo -all")
	if !p.hasAll || p.message != "halo" {
		t.Fatalf("parse -all akhir salah: %+v", p)
	}

	// -all tanpa pesan: flag tetap tercatat (pesan kosong ditolak handleSPR).
	p = parseSPRArgs("-all")
	if !p.hasAll || p.message != "" {
		t.Fatalf("parse -all saja salah: %+v", p)
	}

	// -all + -hide tetap jalan.
	p = parseSPRArgs("-all halo -showfail")
	if !p.hasAll || p.hideDecryptFail {
		t.Fatalf("parse -all + -showfail salah: %+v", p)
	}
}

// sprTestBigGroupInfo membangun grup uji 1000 member mode LID.
func sprTestBigGroupInfo(n int) *types.GroupInfo {
	pts := make([]types.GroupParticipant, n)
	for i := range pts {
		u := fmt.Sprintf("%d", 1000000+i)
		pts[i] = types.GroupParticipant{
			JID: types.NewJID(u, types.HiddenUserServer),
			LID: types.NewJID(u, types.HiddenUserServer),
		}
	}
	return &types.GroupInfo{
		JID:          types.NewJID("120", types.GroupServer),
		Participants: pts,
	}
}

func TestSPRBuildTargetsAll(t *testing.T) {
	info := sprTestGroupInfo()
	targets, skipped := sprBuildTargetsWithResolver(nil, info, sprParsed{hasAll: true}, nil, nil, sprTestResolver(info))
	if len(targets) != 5 {
		t.Fatalf("-all harus 5 target (semua member), dapat %d: %v", len(targets), targets)
	}
	if skipped != 0 {
		t.Fatalf("-all tanpa exclude harus skipped 0, dapat %d", skipped)
	}

	// -all + -e: semua minus yang di-exclude (Dave bentuk PN tetap kena).
	targets2, _ := sprBuildTargetsWithResolver(nil, info, sprParsed{hasAll: true, hasExclude: true}, nil,
		[]types.JID{types.NewJID("6283", types.DefaultUserServer)}, sprTestResolver(info))
	if len(targets2) != 4 {
		t.Fatalf("-all minus Dave harus 4, dapat %v", targets2)
	}
	for _, tg := range targets2 {
		if tg.User == "333" {
			t.Fatalf("Dave seharusnya ter-exclude: %v", targets2)
		}
	}
}

func TestSPRBuildTargetsOver300(t *testing.T) {
	info := sprTestBigGroupInfo(1000)
	includes := make([]types.JID, 1000)
	for i := range includes {
		includes[i] = types.NewJID(fmt.Sprintf("%d", 1000000+i), types.HiddenUserServer)
	}
	targets, skipped := sprBuildTargetsWithResolver(nil, info, sprParsed{}, includes, nil, newSPRResolver(info))
	if len(targets) != 1000 || skipped != 0 {
		t.Fatalf("1000 target harus lolos build (skipped 0), dapat %d target skipped %d", len(targets), skipped)
	}
	chunks := sprChunkTargets(targets, sprMaxTargets)
	if len(chunks) != 4 {
		t.Fatalf("1000 target harus jadi 4 chunk, dapat %d", len(chunks))
	}
	for i, want := range []int{300, 300, 300, 100} {
		if len(chunks[i]) != want {
			t.Fatalf("chunk %d harus %d, dapat %d", i, want, len(chunks[i]))
		}
	}
}

func TestSBPRNewEntryChunk(t *testing.T) {
	info := sprTestGroupInfo()
	entry := sbprNewEntry(info, []types.JID{
		types.NewJID("111", types.HiddenUserServer),
		types.NewJID("222", types.HiddenUserServer), // Carol: PN 6282 terlihat
	})
	if entry == nil || entry.perSender == nil {
		t.Fatalf("entri chunk harus punya perSender kosong (non-nil)")
	}
	if len(entry.perSender) != 0 {
		t.Fatalf("perSender awal harus kosong, dapat %d", len(entry.perSender))
	}
	// Target: LID 111 + 222, plus PN Carol (6282) dari info grup.
	for _, want := range []string{"111", "222", "6282"} {
		if !entry.targets[want] {
			t.Fatalf("entri chunk harus memuat %q, dapat %v", want, entry.targets)
		}
	}
	if len(entry.targets) != 3 {
		t.Fatalf("entri chunk harus 3 kunci, dapat %v", entry.targets)
	}
}
