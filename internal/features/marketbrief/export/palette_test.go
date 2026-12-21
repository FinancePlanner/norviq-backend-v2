package export

import (
	"encoding/json"
	"fmt"
	"image/color"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func hexOf(c color.RGBA) string { return fmt.Sprintf("#%02X%02X%02X", c.R, c.G, c.B) }

// Values copied from docs/precision-identity.md; iOS VigilDesignSystemTests pins the same.
func TestPaletteMatchesPrecisionIdentity(t *testing.T) {
	want := map[string][2]string{ // name: dark, light
		"Page": {"#0A101A", "#F7F4EE"}, "Card": {"#111B2B", "#FFFFFF"}, "Elevated": {"#1B2940", "#EFEBE3"},
		"Rule": {"#344258", "#E2DCD0"}, "Gold": {"#D8B477", "#80612A"}, "Text": {"#E9E9E5", "#111B2B"},
		"Muted": {"#9DA9B8", "#4A5568"}, "Gain": {"#42B894", "#1B6E51"}, "Loss": {"#E16D75", "#AB3640"},
		"Flat": {"#A6AFBA", "#57626E"},
	}
	dv, lv := reflect.ValueOf(Dark), reflect.ValueOf(Light)
	if dv.NumField() != len(want) {
		t.Fatalf("palette has %d fields, want %d", dv.NumField(), len(want))
	}
	for name, hexes := range want {
		d := dv.FieldByName(name).Interface().(color.RGBA)
		l := lv.FieldByName(name).Interface().(color.RGBA)
		if hexOf(d) != hexes[0] || d.A != 0xFF {
			t.Errorf("Dark.%s = %s, want %s", name, hexOf(d), hexes[0])
		}
		if hexOf(l) != hexes[1] || l.A != 0xFF {
			t.Errorf("Light.%s = %s, want %s", name, hexOf(l), hexes[1])
		}
	}
}

// Opt-in drift check: runs where the docs folder is beside the repo (a dev machine), skips in CI.
func TestPaletteAgainstDocFile(t *testing.T) {
	// The docs folder sits beside the repo in the main checkout and two levels up from a worktree.
	candidates := []string{"../../../../../docs/precision-identity.md", "../../../../../../docs/precision-identity.md"}
	if p := os.Getenv("PRECISION_IDENTITY_MD"); p != "" {
		candidates = []string{p}
	}
	var raw []byte
	for _, p := range candidates {
		if b, err := os.ReadFile(p); err == nil {
			raw = b
			break
		}
	}
	if raw == nil {
		t.Skip("precision-identity.md not available")
	}
	// The doc names its tokens by role; map each to the Palette field. The first hex in a row is the dark value.
	docName := map[string]string{
		"Obsidian": "Page", "Midnight Navy": "Card", "Armor Blue": "Elevated", "Steel Slate": "Rule",
		"Champagne Gold": "Gold", "Platinum": "Text", "Muted Silver": "Muted",
		"Positive / gain": "Gain", "Negative / loss": "Loss", "Neutral / unchanged": "Flat",
	}
	row := regexp.MustCompile("^\\|\\s*([^|]+?)\\s*\\|\\s*`(#[0-9A-Fa-f]{6})`")
	found := map[string]bool{}
	dv := reflect.ValueOf(Dark)
	for _, line := range strings.Split(string(raw), "\n") {
		m := row.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		field, ok := docName[m[1]]
		if !ok || found[field] {
			continue
		}
		found[field] = true
		got := hexOf(dv.FieldByName(field).Interface().(color.RGBA))
		if !strings.EqualFold(got, m[2]) {
			t.Errorf("Dark.%s = %s, doc says %s", field, got, m[2])
		}
	}
	for _, field := range docName {
		if !found[field] {
			t.Errorf("doc has no row for %s", field)
		}
	}
}

// paletteTokens maps each Palette field to its DS 2.0 token in
// norviq-web-v2/design/tokens.json (the master the web and iOS generate from).
var paletteTokens = map[string]string{
	"Page": "surface.page", "Card": "surface.card", "Elevated": "surface.raised",
	"Rule": "border.separator", "Gold": "accent.action", "Text": "text.primary",
	"Muted": "text.secondary", "Gain": "data.gain", "Loss": "data.loss", "Flat": "data.flat",
}

// tokensPath finds tokens.json: $DESIGN_TOKENS_JSON (set by
// scripts/check-design-drift.sh, which fails if the file is missing), or a
// norviq-web-v2 checkout beside the repo (the main checkout, or a worktree one
// level deeper). "" when none is there.
func tokensPath(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("DESIGN_TOKENS_JSON"); p != "" {
		return p
	}
	for _, p := range []string{
		"../../../../../norviq-web-v2/design/tokens.json",
		"../../../../../../norviq-web-v2/design/tokens.json",
	} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// Drift check against the design tokens: CI runs it through
// scripts/check-design-drift.sh; elsewhere it skips without a web checkout.
// Light is the token's $value, dark its $extensions.norviq.dark.
func TestPaletteAgainstTokens(t *testing.T) {
	path := tokensPath(t)
	if path == "" {
		t.Skip("norviq-web-v2/design/tokens.json not available (set DESIGN_TOKENS_JSON)")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	// A group may carry DTCG metadata such as "$description" next to its
	// tokens, so tokens are decoded one by one and "$" keys are skipped.
	var doc struct {
		Color map[string]map[string]json.RawMessage `json:"color"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	type token struct {
		Value      string `json:"$value"`
		Extensions struct {
			Norviq struct {
				Dark string `json:"dark"`
			} `json:"norviq"`
		} `json:"$extensions"`
	}
	tokens := struct{ Color map[string]map[string]token }{Color: map[string]map[string]token{}}
	for group, entries := range doc.Color {
		tokens.Color[group] = map[string]token{}
		for key, entry := range entries {
			if strings.HasPrefix(key, "$") {
				continue
			}
			var tok token
			if err := json.Unmarshal(entry, &tok); err != nil {
				t.Fatalf("parse %s: color.%s.%s: %v", path, group, key, err)
			}
			tokens.Color[group][key] = tok
		}
	}
	// An opaque token is #RRGGBB or #RRGGBBFF; the PDF and PNG palettes have no alpha.
	opaque := func(hex string) string {
		if len(hex) == 9 && strings.EqualFold(hex[7:], "FF") {
			return hex[:7]
		}
		return hex
	}
	dv, lv := reflect.ValueOf(Dark), reflect.ValueOf(Light)
	if dv.NumField() != len(paletteTokens) {
		t.Fatalf("palette has %d fields, paletteTokens maps %d", dv.NumField(), len(paletteTokens))
	}
	for field, name := range paletteTokens {
		group, key, _ := strings.Cut(name, ".")
		tok, ok := tokens.Color[group][key]
		if !ok || tok.Value == "" || tok.Extensions.Norviq.Dark == "" {
			t.Errorf("%s: token color.%s is missing or has no light/dark value in %s", field, name, path)
			continue
		}
		for _, c := range []struct {
			mode, want string
			got        color.RGBA
		}{
			{"Light", opaque(tok.Value), lv.FieldByName(field).Interface().(color.RGBA)},
			{"Dark", opaque(tok.Extensions.Norviq.Dark), dv.FieldByName(field).Interface().(color.RGBA)},
		} {
			if !strings.EqualFold(hexOf(c.got), c.want) {
				t.Errorf("%s.%s = %s, tokens.json color.%s says %s", c.mode, field, hexOf(c.got), name, c.want)
			}
		}
	}
}
