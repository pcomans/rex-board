// Package records keeps one JSON file per workspace in the state folder:
// $REX_BOARD_HOME/.rex-board/<repo key>--<name>.json. Fields keep their order
// and any field rex-board doesn't know stays as it is.
package records

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pcomans/rex-board/internal/lock"
)

// A Record is a workspace's JSON object, in its file's field order.
type Record struct {
	File string
	keys []string
	vals map[string]json.RawMessage
}

// New is an empty record for file.
func New(file string) *Record { return &Record{File: file, vals: map[string]json.RawMessage{}} }

// Read loads a record. ok is false if the file is missing or isn't a JSON object.
func Read(file string) (*Record, bool) {
	r, err := Load(file)
	return r, err == nil
}

// Load preserves the cause when a caller must distinguish absence from a
// failed read before acknowledging external work.
func Load(file string) (*Record, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return Parse(file, b)
}

// Parse reads a record from its JSON text.
func Parse(file string, b []byte) (*Record, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return nil, errors.New("not a JSON object")
	}
	r := New(file)
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		r.put(t.(string), v) // a key in an object is always a string
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	} // closing brace
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("unexpected data after workspace record")
	}
	return r, nil
}

func (r *Record) put(k string, v json.RawMessage) {
	if _, ok := r.vals[k]; !ok {
		r.keys = append(r.keys, k)
	}
	r.vals[k] = v
}

// Str is a field as `jq -r` prints it, but "" for null or a missing field.
func (r *Record) Str(k string) string {
	v, ok := r.vals[k]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(v, &s) == nil {
		return s
	}
	if string(v) == "null" {
		return ""
	}
	return string(v)
}

// Has is true if the field is set: there, and not null.
func (r *Record) Has(k string) bool {
	v, ok := r.vals[k]
	return ok && string(v) != "null"
}

// Or is the field, or other's if it isn't set.
func (r *Record) Or(k, other string) string {
	if r.Has(k) {
		return r.Str(k)
	}
	return r.Str(other)
}

// SetString sets a field to a string, adding it at the end if it's new.
func (r *Record) SetString(k, v string) { r.put(k, quote(v)) }

// SetInt sets a field to a number.
func (r *Record) SetInt(k string, n int) { r.put(k, json.RawMessage(strconv.Itoa(n))) }

// SetNull sets a field to null.
func (r *Record) SetNull(k string) { r.put(k, json.RawMessage("null")) }

// quote is s as a JSON string, as jq writes it: <, > and & as they are.
func quote(s string) json.RawMessage {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // a string always encodes
	return bytes.TrimRight(b.Bytes(), "\n")
}

// JSON is the record as jq prints it: indented by two spaces.
func (r *Record) JSON() ([]byte, error) {
	var c bytes.Buffer
	c.WriteByte('{')
	for i, k := range r.keys {
		if i > 0 {
			c.WriteByte(',')
		}
		c.Write(quote(k))
		c.WriteByte(':')
		c.Write(r.vals[k])
	}
	c.WriteByte('}')
	return Indent(c.Bytes())
}

// Indent formats JSON text as jq does, with a final newline.
func Indent(b []byte) ([]byte, error) {
	var out bytes.Buffer
	if err := json.Indent(&out, b, "", "  "); err != nil {
		return nil, err
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// Write saves a record, replacing the file in one step.
func (r *Record) Write() error {
	b, err := r.JSON()
	if err != nil {
		return err
	}
	return WriteFile(r.File, b)
}

// WriteFile replaces a file in one step: written aside, then moved over it.
func WriteFile(file string, b []byte) error {
	tmp := fmt.Sprintf("%s.tmp.%d", file, os.Getpid())
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

// All lists every record file in the state folder, sorted by name.
func All(stateDir string) []string {
	files, _ := List(stateDir)
	return files
}

// List reports directory errors to callers that need a complete inventory.
func List(stateDir string) ([]string, error) {
	ents, err := os.ReadDir(stateDir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range ents {
		n := e.Name()
		if !strings.HasPrefix(n, ".") && strings.HasSuffix(n, ".json") && strings.Contains(strings.TrimSuffix(n, ".json"), "--") {
			files = append(files, filepath.Join(stateDir, n))
		}
	}
	return files, nil
}

// lockRecords takes the lock that changes to records are made under, so two
// processes changing the same record never undo each other.
func lockRecords(file string) (*lock.Lock, error) {
	l, ok, err := lock.Wait(filepath.Join(filepath.Dir(file), "state.lock"), 30*time.Second)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("couldn't lock the workspace records")
	}
	return l, nil
}

// Update changes the record in file as it is now, under the records lock.
func Update(file string, change func(*Record)) error {
	l, err := lockRecords(file)
	if err != nil {
		return err
	}
	defer l.Release()
	r, ok := Read(file)
	if !ok {
		return fmt.Errorf("couldn't read %s", file)
	}
	change(r)
	return r.Write()
}

// Remove deletes a record, under the same lock as changes to it.
func Remove(file string) error {
	l, err := lockRecords(file)
	if err != nil {
		return err
	}
	defer l.Release()
	if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
