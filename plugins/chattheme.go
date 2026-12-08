package plugins

import (
	"context"
	"strconv"
	"strings"
	"time"

	"wabot-go/internal/store"

	waE2E "github.com/polymorfa/hypermeow/proto/waE2E"
	"google.golang.org/protobuf/proto"
)

// Shared Chat Theme (pastebin GN5bpgSE, daftar ID eCqfBgEt): bot mengirim
// protocol message tipe 34 (CHAT_THEME_SETTING) ke grup, dan tema grup
// berubah untuk SEMUA anggota. Empat varian, masing-masing satu plugin:
// .themecustom (gambar sendiri), .themestock (wallpaper bawaan WA),
// .themeanim (wallpaper bergerak), .themecolor (warna polos).
//
// Pengiriman lewat SendMessage biasa: hypermeow mengenkripsi pesan grup
// dengan sender key + padding (sama seperti script Baileys), dan send.go
// memetakan protocol message ini ke stanza <message type="media"> dengan
// enc mediatype="chat_theme". Upload wallpaper custom lewat
// UploadChatWallpaper (HKDF "WhatsApp Chat Wallpaper Keys" + MMS path
// "chat-wallpaper-image"), primitif yang sama dengan script referensi.
//
// Semua perintah memakai gerbang moderasi (.setpp): hanya di grup, dan
// hanya admin/owner — tema grup adalah pengaturan bersama, bukan untuk
// sembarang anggota.

// themeColorSchemeIDs: 81 colorSchemeId dari daftar ID referensi.
var themeColorSchemeIDs = []string{
	"Default@Minimal",
	"Default-Blue@Minimal",
	"Default-Blue@Tonal@Minimal",
	"Sky-Blue@Minimal",
	"Sky-Blue@Tonal@Minimal",
	"Default-Mono@Minimal",
	"Default-Mono@Tonal@Minimal",
	"WhatsApp-Green",
	"WhatsApp-Green@Minimal",
	"Royal-Blue",
	"Royal-Blue@Tonal",
	"Royal-Blue@Minimal",
	"Royal-Blue@Tonal@Minimal",
	"Pearl-Indigo",
	"Pearl-Indigo@Tonal",
	"Pearl-Indigo@Minimal",
	"Pearl-Indigo@Tonal@Minimal",
	"Dark-Cerulean",
	"Dark-Cerulean@Tonal",
	"Dark-Cerulean@Minimal",
	"Dark-Cerulean@Tonal@Minimal",
	"Tyrian-Purple",
	"Tyrian-Purple@Tonal",
	"Tyrian-Purple@Minimal",
	"Tyrian-Purple@Tonal@Minimal",
	"Dune-Mono",
	"Dune-Mono@Tonal",
	"Dune-Mono@Minimal",
	"Dune-Mono@Tonal@Minimal",
	"Sunset-Orange",
	"Sunset-Orange@Tonal",
	"Sunset-Orange@Minimal",
	"Sunset-Orange@Tonal@Minimal",
	"Charcoal-Green",
	"Charcoal-Green@Tonal",
	"Charcoal-Green@Minimal",
	"Charcoal-Green@Tonal@Minimal",
	"Merino-Teal",
	"Merino-Teal@Tonal",
	"Merino-Teal@Minimal",
	"Merino-Teal@Tonal@Minimal",
	"Persian-Plum",
	"Persian-Plum@Tonal",
	"Persian-Plum@Minimal",
	"Persian-Plum@Tonal@Minimal",
	"Brown",
	"Brown@Tonal",
	"Brown@Minimal",
	"Brown@Tonal@Minimal",
	"Cream",
	"Cream@Tonal",
	"Cream@Minimal",
	"Cream@Tonal@Minimal",
	"Emerald",
	"Emerald@Tonal",
	"Emerald@Minimal",
	"Emerald@Tonal@Minimal",
	"Lemon",
	"Lemon@Tonal",
	"Lemon@Minimal",
	"Lemon@Tonal@Minimal",
	"Lime",
	"Lime@Tonal",
	"Lime@Minimal",
	"Lime@Tonal@Minimal",
	"Pink",
	"Pink@Tonal",
	"Pink@Minimal",
	"Pink@Tonal@Minimal",
	"Red",
	"Red@Tonal",
	"Red@Minimal",
	"Red@Tonal@Minimal",
	"Sunrise-Orange",
	"Sunrise-Orange@Tonal",
	"Sunrise-Orange@Minimal",
	"Sunrise-Orange@Tonal@Minimal",
	"Warm-Yellow",
	"Warm-Yellow@Tonal",
	"Warm-Yellow@Minimal",
	"Warm-Yellow@Tonal@Minimal",
}

// themeStockImageIDs: 57 stockImageId dari daftar ID referensi.
var themeStockImageIDs = []string{
	"wallpaper_agave_cactus_orange_stucco_wall_001",
	"wallpaper_airplane_palm_tree_001",
	"wallpaper_beach_palm_trees_001",
	"wallpaper_beach_top_view_bileffahi_001",
	"wallpaper_black_sand_beach_hawaii_001",
	"wallpaper_bloom_001",
	"wallpaper_blue_gray_001",
	"wallpaper_burger_hotdog_floaties_001",
	"wallpaper_buttes_in_monument_valley_arizona_001",
	"wallpaper_charcoal_heart_001",
	"wallpaper_chrome_cherry_001",
	"wallpaper_chrome_metal_001",
	"wallpaper_clear_organic_resin_in_dark_001",
	"wallpaper_clear_resin_sculpture_001",
	"wallpaper_copper_blue_001",
	"wallpaper_dark_iridescent_liquid_001",
	"wallpaper_daytime_snow_covered_desert_001",
	"wallpaper_disco_tomato_001",
	"wallpaper_dusk_001",
	"wallpaper_fall_grand_teton_mountains_wyoming_001",
	"wallpaper_fresh_rose_001",
	"wallpaper_glossy_heart_001",
	"wallpaper_glossy_star_001",
	"wallpaper_green_meadow_on_hill_001",
	"wallpaper_heart_and_bubble_001",
	"wallpaper_heart_necklace_001",
	"wallpaper_icebergs_floating_over_sea_greenland_001",
	"wallpaper_joshua_tree_moon_001",
	"wallpaper_kauai_shore_hawaii_001",
	"wallpaper_laser_001",
	"wallpaper_late_night_001",
	"wallpaper_leak_001",
	"wallpaper_lilac_001",
	"wallpaper_looking_up_palm_trees_001",
	"wallpaper_mesa_arch_utah_001",
	"wallpaper_migrating_bird_sun_001",
	"wallpaper_moon_maple_tree_001",
	"wallpaper_morning_001",
	"wallpaper_muk_001",
	"wallpaper_neon_dusk_001",
	"wallpaper_night_001",
	"wallpaper_orange_001",
	"wallpaper_peach_001",
	"wallpaper_prism_cake_001",
	"wallpaper_rhinestone_stickers_001",
	"wallpaper_rock_joshua_tree_national_park_001",
	"wallpaper_soft_grape_001",
	"wallpaper_soft_lemon_001",
	"wallpaper_space_001",
	"wallpaper_star_shape_balloons_001",
	"wallpaper_sunrise_yosemite_national_park_001",
	"wallpaper_sunset_001",
	"wallpaper_sunset_icebergs_greenland_001",
	"wallpaper_sunset_snowy_mountain_ridge_alaska_001",
	"wallpaper_vermilion_cliffs_national_monument_001",
	"wallpaper_violet_001",
	"wallpaper_winding_road_utah_001",
}

// themeAnimatedWallpaperIDs: 4 animatedWallpaperId dari daftar ID referensi.
var themeAnimatedWallpaperIDs = []string{
	"gradient",
	"iridescent",
	"aurora",
	"lavaLamp",
}

// sendChatTheme mengirim protocol message CHAT_THEME_SETTING (tipe 34) ke
// grup saat ini. SettingTimestampMS diisi di sini (wajib, milidetik).
func sendChatTheme(ctx context.Context, mctx *store.MessageContext, setting *waE2E.ChatThemeSetting) error {
	setting.SettingTimestampMS = proto.Int64(time.Now().UnixMilli())
	msg := &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{
		Type:             waE2E.ProtocolMessage_CHAT_THEME_SETTING.Enum(),
		ChatThemeSetting: setting,
	}}
	_, err := mctx.Client.SendMessage(ctx, mctx.Chat, msg)
	return err
}

// parseThemeDim membaca dim 0..1 (kegelapan wallpaper) dari satu argumen.
func parseThemeDim(s string) (float32, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 32)
	if err != nil || f < 0 || f > 1 {
		return 0, false
	}
	return float32(f), true
}

func themeHas(list []string, v string) bool {
	for _, item := range list {
		if item == v {
			return true
		}
	}
	return false
}

// parseThemeHex membaca warna #RRGGBB / RRGGBB / 0xRRGGBB (alpha FF) atau
// AARRGGBB menjadi uint32 ARGB.
func parseThemeHex(s string) (uint32, bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "#")
	s = strings.TrimPrefix(s, "0x")
	s = strings.TrimPrefix(s, "0X")
	if len(s) == 6 {
		s = "FF" + s
	}
	if len(s) != 8 {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return 0, false
	}
	return uint32(v), true
}
