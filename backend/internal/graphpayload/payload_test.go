package graphpayload

import (
	"encoding/json"
	"reflect"
	"testing"
)

func looseGraph() map[string]any {
	return map[string]any{
		"center": "anime-21",
		"nodes": []any{
			map[string]any{
				"id":    "anime-21",
				"label": "One Piece",
				"type":  "anime",
				"group": "center",
				"image": "https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx21.jpg",
			},
			map[string]any{
				"id":       "staff-101187",
				"label":    "Takahiro Yoshimatsu",
				"type":     "staff",
				"group":    "staff",
				"category": "key_animation",
				"image":    "https://s4.anilist.co/file/anilistcdn/staff/large/n101187.png",
			},
			map[string]any{
				"id":    "anime-99",
				"label": "Other Show",
				"type":  "anime",
				"group": "related",
				"image": "https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx99.jpg",
			},
		},
		"links": []any{
			map[string]any{
				"source":   "staff-101187",
				"target":   "anime-21",
				"type":     "worked_on",
				"category": "key_animation",
				"role":     []any{"Key Animation"},
			},
			map[string]any{
				"source": "staff-101187",
				"target": "anime-99",
				"type":   "worked_on",
				"role":   "Animation Director",
			},
			map[string]any{
				// Dangling endpoint not present in nodes — must survive round-trip.
				"source": "staff-404",
				"target": "anime-21",
				"type":   "worked_on",
			},
		},
	}
}

func TestCompactLooseV2RoundTrip(t *testing.T) {
	compact := CompactLoose(looseGraph())

	if compact.Version != 2 {
		t.Fatalf("expected version 2, got %d", compact.Version)
	}
	// Endpoints of the first link must be integer node indexes.
	if src, ok := compact.Links[0].Source.(int); !ok || src != 1 {
		t.Fatalf("expected link source index 1, got %#v", compact.Links[0].Source)
	}
	// Roles must be dictionary indexes.
	if _, ok := compact.Links[0].Role.(int); !ok {
		t.Fatalf("expected role index, got %#v", compact.Links[0].Role)
	}
	// Images must be prefix-encoded.
	if img, _ := compact.Nodes[0].Image.(string); img != "0:bx21.jpg" {
		t.Fatalf("expected prefix-encoded image, got %#v", compact.Nodes[0].Image)
	}
	// Dangling endpoint stays a string ID.
	if src, ok := compact.Links[2].Source.(string); !ok || src != "staff-404" {
		t.Fatalf("expected dangling source to stay string, got %#v", compact.Links[2].Source)
	}

	data, err := json.Marshal(compact)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := Decode(data)
	if err != nil {
		t.Fatal(err)
	}

	if decoded.Center != "anime-21" {
		t.Errorf("center = %q", decoded.Center)
	}
	wantImages := []string{
		"https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx21.jpg",
		"https://s4.anilist.co/file/anilistcdn/staff/large/n101187.png",
		"https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx99.jpg",
	}
	for i, want := range wantImages {
		if got := decoded.Nodes[i].Image; got != want {
			t.Errorf("node %d image = %#v, want %q", i, got, want)
		}
	}
	if decoded.Nodes[1].Category != "key_animation" {
		t.Errorf("node 1 category = %q", decoded.Nodes[1].Category)
	}

	if decoded.Links[0].Source != "staff-101187" || decoded.Links[0].Target != "anime-21" {
		t.Errorf("link 0 endpoints = %q -> %q", decoded.Links[0].Source, decoded.Links[0].Target)
	}
	if !reflect.DeepEqual(decoded.Links[0].Role, []any{"Key Animation"}) {
		t.Errorf("link 0 role = %#v", decoded.Links[0].Role)
	}
	if decoded.Links[1].Role != "Animation Director" {
		t.Errorf("link 1 role = %#v", decoded.Links[1].Role)
	}
	if decoded.Links[2].Source != "staff-404" {
		t.Errorf("link 2 source = %q", decoded.Links[2].Source)
	}
	if decoded.Links[0].Type != "worked_on" {
		t.Errorf("link 0 type = %q", decoded.Links[0].Type)
	}
}

func TestDecodeLegacyV1(t *testing.T) {
	// Hand-written v1 payload: string endpoints, inline roles, full image URLs.
	v1 := `{
		"c": "anime-21",
		"n": [
			{"i": "anime-21", "l": "One Piece", "t": 0, "g": 0,
			 "m": "https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx21.jpg"},
			{"i": "staff-101187", "l": "Takahiro Yoshimatsu", "t": 1, "g": 1, "c": 0}
		],
		"l": [
			{"s": "staff-101187", "t": "anime-21", "k": 0, "c": 0, "r": ["Key Animation"]}
		],
		"o": {"nt": ["anime", "staff"], "ng": ["center", "staff"], "lt": ["worked_on"], "ct": ["key_animation"]}
	}`

	decoded, err := Decode([]byte(v1))
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Nodes[0].Image != "https://s4.anilist.co/file/anilistcdn/media/anime/cover/large/bx21.jpg" {
		t.Errorf("v1 image = %#v", decoded.Nodes[0].Image)
	}
	if decoded.Links[0].Source != "staff-101187" || decoded.Links[0].Target != "anime-21" {
		t.Errorf("v1 endpoints = %q -> %q", decoded.Links[0].Source, decoded.Links[0].Target)
	}
	if !reflect.DeepEqual(decoded.Links[0].Role, []any{"Key Animation"}) {
		t.Errorf("v1 role = %#v", decoded.Links[0].Role)
	}
	if decoded.Nodes[1].Category != "key_animation" {
		t.Errorf("v1 category = %q", decoded.Nodes[1].Category)
	}
}

func TestDecodeVerbose(t *testing.T) {
	verbose := `{
		"center": "anime-21",
		"nodes": [{"id": "anime-21", "label": "One Piece", "type": "anime", "group": "center"}],
		"links": [{"source": "a", "target": "b", "type": "worked_on", "role": "Director"}]
	}`
	decoded, err := Decode([]byte(verbose))
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Nodes[0].ID != "anime-21" || decoded.Links[0].Role != "Director" {
		t.Errorf("verbose decode = %#v", decoded)
	}
}
