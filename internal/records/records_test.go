package records

import (
	"os"
	"path/filepath"
	"testing"
)

// A record as rex-board writes it, with a field from a newer version
// (an object) that this one doesn't know.
const sample = `{
  "name": "first-one",
  "repo": "/src/alpha",
  "pr": 44,
  "extra": {
    "nested": [
      1,
      "<b>"
    ]
  },
  "session_id": null,
  "status": "active"
}
`

func write(t *testing.T, text string) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "alpha--first-one.json")
	if err := os.WriteFile(f, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestRoundTripKeepsOrderAndUnknownFields(t *testing.T) {
	r, ok := Read(write(t, sample))
	if !ok {
		t.Fatal("not read")
	}
	b, err := r.JSON()
	if err != nil || string(b) != sample {
		t.Errorf("JSON = %s, %v", b, err)
	}
	if r.Str("name") != "first-one" || r.Str("pr") != "44" || r.Str("session_id") != "" || r.Str("missing") != "" {
		t.Errorf("Str: %q %q %q", r.Str("name"), r.Str("pr"), r.Str("session_id"))
	}
	if r.Has("session_id") || r.Has("missing") || !r.Has("pr") {
		t.Error("Has is wrong")
	}
	if r.Or("display", "name") != "first-one" {
		t.Errorf("Or = %q", r.Or("display", "name"))
	}
}

func TestUpdateChangesInPlaceAndAddsAtTheEnd(t *testing.T) {
	f := write(t, sample)
	err := Update(f, func(r *Record) {
		r.SetString("status", "archived")
		r.SetNull("pr")
		r.SetInt("count", 3)
		r.SetString("display", "a <b> & c")
	})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(f)
	want := `{
  "name": "first-one",
  "repo": "/src/alpha",
  "pr": null,
  "extra": {
    "nested": [
      1,
      "<b>"
    ]
  },
  "session_id": null,
  "status": "archived",
  "count": 3,
  "display": "a <b> & c"
}
`
	if string(b) != want {
		t.Errorf("after Update:\n%s", b)
	}
	if left, _ := filepath.Glob(f + ".tmp*"); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}

func TestBrokenOrMissingRecords(t *testing.T) {
	for _, text := range []string{"", "not json", "[1]", `{"name": "x"`} {
		if _, ok := Read(write(t, text)); ok {
			t.Errorf("%q read as a record", text)
		}
	}
	f := filepath.Join(t.TempDir(), "gone--x.json")
	if _, ok := Read(f); ok {
		t.Error("a missing file read as a record")
	}
	if err := Update(f, func(*Record) {}); err == nil {
		t.Error("updated a missing record")
	}
	if err := Remove(f); err != nil {
		t.Errorf("Remove of a missing record: %v", err)
	}
}

func TestAll(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"b--two.json", "a--one.json", ".hidden--x.json", "repos", "snapshot.json", "a--one.json.tmp.1"} {
		os.WriteFile(filepath.Join(dir, n), []byte("{}"), 0o644)
	}
	got := All(dir)
	if len(got) != 2 || filepath.Base(got[0]) != "a--one.json" || filepath.Base(got[1]) != "b--two.json" {
		t.Errorf("All = %q", got)
	}
}

func TestLoadDistinguishesMissingAndMalformedRecords(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "absent")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, text := range []string{"{", `{"name":"cut off"`, `{}{}`, `{} trailing`} {
		if _, err := Load(write(t, text)); err == nil || os.IsNotExist(err) {
			t.Fatalf("invalid %q: %v", text, err)
		}
	}
}
