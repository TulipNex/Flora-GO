package plugins

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"wabot-go/internal/config"
	"wabot-go/internal/identity"
	"wabot-go/internal/logfmt"
	"wabot-go/internal/store"

	whatsmeow "github.com/polymorfa/hypermeow"
	"github.com/polymorfa/hypermeow/types"
	"github.com/polymorfa/hypermeow/types/events"
)

// ownerLIDs adalah LID yang sudah terbukti milik owner (dipelajari dari
// pesan owner yang berhasil di-resolve PN-nya, lalu disimpan ke
// owner_lids.json supaya tahan restart). Perlu karena pesan owner sering
// datang hanya sebagai LID tanpa SenderAlt, dan peta LID<->PN di store
// tidak selalu punya pasangannya — akibatnya IsOwner kadang gagal dan
// gerbang moderasi menolak owner secara acak (terlihat 2026-12-07:
// .themeanim ditolak 17:14, lolos 17:15, .themestock ditolak 17:18,
// padahal pengirimnya sama).
var (
	ownerLIDsMu sync.RWMutex
	ownerLIDs   = map[string]string{} // LID user-part -> PN user-part owner
)

func init() {
	loadOwnerLIDs()
}

func ownerLIDsPath() string {
	exe, err := os.Executable()
	if err != nil {
		return "owner_lids.json"
	}
	return filepath.Join(filepath.Dir(exe), "owner_lids.json")
}

func loadOwnerLIDs() {
	data, err := os.ReadFile(ownerLIDsPath())
	if err != nil {
		return
	}
	var m map[string]string
	if err := json.Unmarshal(data, &m); err != nil {
		return
	}
	ownerLIDsMu.Lock()
	defer ownerLIDsMu.Unlock()
	for lid, pn := range m {
		if lid != "" && pn != "" && isOwnerPNString(pn) {
			ownerLIDs[lid] = pn
		}
	}
}

func saveOwnerLIDs() {
	ownerLIDsMu.RLock()
	m := make(map[string]string, len(ownerLIDs))
	for lid, pn := range ownerLIDs {
		m[lid] = pn
	}
	ownerLIDsMu.RUnlock()
	data, err := json.Marshal(m)
	if err != nil {
		return
	}
	_ = os.WriteFile(ownerLIDsPath(), data, 0644)
}

func isOwnerPNString(pn string) bool {
	for _, owner := range config.OwnerNumbers {
		if pn == owner {
			return true
		}
	}
	return false
}

// learnOwnerLID mencatat LID pengirim sebagai milik owner, dipanggil saat
// PN pengirim terbukti owner (lewat SenderAlt atau resolve). Disimpan ke
// disk supaya gerbang owner tidak bergantung pada ada-tidaknya SenderAlt
// di tiap pesan.
func learnOwnerLID(mctx *store.MessageContext, pn types.JID) {
	lidUser := identity.UserPart(mctx.Sender)
	pnUser := identity.UserPart(pn)
	if lidUser == "" || pnUser == "" || !isOwnerPNString(pnUser) {
		return
	}
	ownerLIDsMu.Lock()
	_, known := ownerLIDs[lidUser]
	if !known {
		ownerLIDs[lidUser] = pnUser
	}
	ownerLIDsMu.Unlock()
	if !known {
		saveOwnerLIDs()
	}
}

func isKnownOwnerLID(jid types.JID) bool {
	lidUser := identity.UserPart(jid)
	if lidUser == "" {
		return false
	}
	ownerLIDsMu.RLock()
	defer ownerLIDsMu.RUnlock()
	pn, ok := ownerLIDs[lidUser]
	return ok && isOwnerPNString(pn)
}

// IsOwner mengecek apakah pengirim pesan adalah salah satu owner bot.
func IsOwner(mctx *store.MessageContext) bool {
	if isJIDOwner(mctx.Sender) {
		return true
	}
	if mctx.RawEvt != nil && isJIDOwner(mctx.RawEvt.Info.SenderAlt) {
		learnOwnerLID(mctx, mctx.RawEvt.Info.SenderAlt)
		return true
	}
	if pn, ok := resolveSenderPN(mctx); ok && isJIDOwner(pn) {
		learnOwnerLID(mctx, pn)
		return true
	}
	if isKnownOwnerLID(mctx.Sender) {
		return true
	}
	return isSelfSender(mctx) && SelfCommandEnabled()
}

func resolveSenderPN(mctx *store.MessageContext) (types.JID, bool) {
	var alt types.JID
	if mctx.RawEvt != nil {
		alt = mctx.RawEvt.Info.SenderAlt
	}
	return identity.ResolvePN(context.Background(), mctx.Client, mctx.Sender, alt)
}

func IsOwnerEvent(evt *events.Message) bool {
	if isJIDOwner(evt.Info.Sender) {
		return true
	}
	return isJIDOwner(evt.Info.SenderAlt)
}

func isJIDOwner(jid types.JID) bool {
	if len(config.OwnerNumbers) == 0 {
		return false
	}
	user := identity.UserPart(jid)
	if user == "" {
		return false
	}
	for _, owner := range config.OwnerNumbers {
		if user == owner {
			return true
		}
	}
	return false
}

func requireOwner(mctx *store.MessageContext) string {
	if !IsOwner(mctx) {
		return "Command ini khusus owner."
	}
	return ""
}

func IsOwnerOrTrusted(ctx context.Context, mctx *store.MessageContext) bool {
	if IsOwner(mctx) {
		return true
	}
	var senderAlt types.JID
	if mctx.RawEvt != nil {
		senderAlt = mctx.RawEvt.Info.SenderAlt
	}
	ok, err := store.GroupsFor(mctx.Client).IsUserTrusted(ctx, mctx.Sender, senderAlt)
	if err != nil {
		logfmt.Error("Gagal cek trust Flora untuk %s: %v\n", mctx.Sender.String(), err)
		return false
	}
	return ok
}

func IsOwnerOrTrustedEvent(ctx context.Context, client *whatsmeow.Client, evt *events.Message) bool {
	if IsOwnerEvent(evt) {
		return true
	}
	ok, err := store.GroupsFor(client).IsUserTrusted(ctx, evt.Info.Sender, evt.Info.SenderAlt)
	if err != nil {
		logfmt.Error("Gagal cek trust Flora untuk %s: %v\n", evt.Info.Sender.String(), err)
		return false
	}
	return ok
}

func resolveBanTarget(mctx *store.MessageContext) (types.JID, error) {
	if mentioned := mctx.MentionedJIDs(); len(mentioned) > 0 {
		jid, err := types.ParseJID(mentioned[0])
		if err != nil {
			return types.JID{}, fmt.Errorf("JID mention tidak valid")
		}
		return jid.ToNonAD(), nil
	}
	if quoted := mctx.QuotedParticipant(); quoted != "" {
		jid, err := types.ParseJID(quoted)
		if err != nil {
			return types.JID{}, fmt.Errorf("JID reply tidak valid")
		}
		return jid.ToNonAD(), nil
	}
	if len(mctx.Args) > 0 {
		jid, err := ParsePhoneToJID(mctx.Args[0])
		if err != nil {
			return types.JID{}, err
		}
		return jid.ToNonAD(), nil
	}
	return types.JID{}, fmt.Errorf("tag (@user), reply pesan target, atau sertakan nomor — contoh: .ban 6281234567890")
}
