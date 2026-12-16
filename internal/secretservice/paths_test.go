//go:build linux

package secretservice

import "testing"

func TestItemDBusIDRoundTrip(t *testing.T) {
	for _, name := range []string{
		"i0123456789abcdef",
		"cli-inserted",
		"with space",
		"with.dot",
		"x",
		"x6162",
		"ünïcode",
		"",
		"slash/name",
	} {
		id := ItemDBusID(name)

		if name == "" {
			// The empty name cannot be a valid element; the caller filters it.
			if id != "x" {
				t.Fatalf("ItemDBusID(%q) = %q, want %q", name, id, "x")
			}

			continue
		}

		if !isPathSafe(id) {
			t.Fatalf("ItemDBusID(%q) = %q is not a valid path element", name, id)
		}
		if got := ItemNameFromDBusID(id); got != name {
			t.Fatalf("round trip: ItemNameFromDBusID(ItemDBusID(%q)) = %q", name, got)
		}
	}
}

func TestItemDBusIDVerbatimForSafeNames(t *testing.T) {
	// Generated IDs keep their historic layout.
	if got := ItemDBusID("i0123456789abcdef"); got != "i0123456789abcdef" {
		t.Fatalf("safe id was rewritten: %q", got)
	}
	// A name starting with "x" must be encoded so decoding stays unambiguous.
	if got := ItemDBusID("xyz"); got == "xyz" {
		t.Fatalf("x-prefixed name must be encoded, got %q", got)
	}
}

func TestItemDBusPathHasNoHyphens(t *testing.T) {
	p := ItemDBusPath("default", "cli-inserted")
	if str := string(p); len(str) == 0 {
		t.Fatal("empty path")
	}

	for _, r := range string(p) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '/':
		default:
			t.Fatalf("path %q contains invalid character %q", p, r)
		}
	}
}

func TestValidateItemPathRejectsEscapesAndReserved(t *testing.T) {
	m := mapper{prefix: "secret-service"}

	badCases := []struct {
		name       string
		collection string
		dbusID     string
	}{
		{"empty_id", "default", ""},
		{"dot_encoded", "default", ItemDBusID(".")},
		{"dotdot_encoded", "default", ItemDBusID("..")},
		{"traversal_encoded", "default", ItemDBusID("../../outside/secret")},
		{"slash_encoded", "default", ItemDBusID("sub/secret")},
		{"backslash_encoded", "default", ItemDBusID(`sub\secret`)},
		{"nul_encoded", "default", ItemDBusID("a\x00b")},
		{"reserved_meta_encoded", "default", ItemDBusID("_meta")},
		{"reserved_underscore_verbatim", "default", "_meta"},
		{"reserved_collection", "_aliases", "item1"},
		{"dotdot_collection", "..", "item1"},
		{"slash_in_dbusid", "default", "a/b"},
		{"dash_in_dbusid", "default", "bad-id"},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if got, ok := m.validateItemPath(tc.collection, tc.dbusID); ok {
				t.Fatalf("validateItemPath(%q, %q) = (%q, true), want false", tc.collection, tc.dbusID, got)
			}
		})
	}

	// Valid item IDs (both verbatim and x-hex encoded) must succeed and stay confined.
	goodCases := []struct {
		collection string
		itemName   string
	}{
		{"default", "i0123456789abcdef"},
		{"default", "cli-inserted"},
		{"default", "with space"},
		{"default", "with.dot"},
		{"default", "xyz"},
		{"session", "i0123456789abcdef"},
	}
	for _, tc := range goodCases {
		id := ItemDBusID(tc.itemName)
		got, ok := m.validateItemPath(tc.collection, id)
		if !ok || got != tc.itemName {
			t.Fatalf("validateItemPath(%q, %q) = (%q, %v), want (%q, true)", tc.collection, id, got, ok, tc.itemName)
		}
	}
}

func TestParsePathsStrict(t *testing.T) {
	if _, _, err := parseItemPath("/org/freedesktop/secrets/collection/default/a/b"); err == nil {
		t.Fatal("parseItemPath accepted multi-segment item path")
	}
	if _, _, err := parseItemPath("/org/freedesktop/secrets/collection/_meta/item1"); err == nil {
		t.Fatal("parseItemPath accepted reserved _-prefixed collection")
	}
	if _, _, err := parseItemPath("/org/freedesktop/secrets/collection/default/bad-id"); err == nil {
		t.Fatal("parseItemPath accepted non-path-safe D-Bus ID")
	}
	if _, err := parseCollectionPath("/org/freedesktop/secrets/collection/_meta"); err == nil {
		t.Fatal("parseCollectionPath accepted reserved _-prefixed collection")
	}
	if _, err := parseCollectionPath("/org/freedesktop/secrets/collection/.."); err == nil {
		t.Fatal("parseCollectionPath accepted dotdot collection")
	}
	if _, ok := IsAliasPath("/org/freedesktop/secrets/aliases/bad-alias"); ok {
		t.Fatal("IsAliasPath accepted non-path-safe alias")
	}
}
