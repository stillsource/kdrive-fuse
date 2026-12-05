package manifest

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// formatHeader is the first line written to every manifest, so a future format
// change can migrate the file rather than break it. Legacy files (no header)
// load as v1.
const formatHeader = "# kdrive-manifest v1"

// Load reads a manifest from path. A missing file yields an empty manifest and
// a nil error — the first sync has no baseline yet.
func Load(path string) (*Manifest, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return New(), nil
		}
		return nil, fmt.Errorf("manifest: open %s: %w", path, err)
	}
	defer f.Close() //nolint:errcheck // read-only

	m := New()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024) // tolerate long path lines
	n := 0
	for sc.Scan() {
		n++
		text := sc.Text()
		if text == "" {
			continue
		}
		if strings.HasPrefix(text, "#") {
			if v, ok := strings.CutPrefix(text, "# kdrive-manifest "); ok {
				if ver := strings.TrimSpace(v); ver != "v1" {
					return nil, fmt.Errorf("manifest: %s: unsupported format version %q", path, ver)
				}
			}
			continue // header or comment line — never a data record
		}
		e, rel, err := parseLine(text)
		if err != nil {
			return nil, fmt.Errorf("manifest: %s line %d: %w", path, n, err)
		}
		m.entries[rel] = e
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("manifest: read %s: %w", path, err)
	}
	return m, nil
}

// parseLine parses one TSV record: size, local_mtime, remote_id, remote_mtime,
// relpath. relpath is everything after the fourth tab, so tabs inside a path
// are preserved.
func parseLine(text string) (Entry, string, error) {
	f := strings.SplitN(text, "\t", 5)
	if len(f) < 5 {
		return Entry{}, "", fmt.Errorf("expected 5 tab-separated fields, got %d", len(f))
	}
	var n [4]int64
	for i := 0; i < 4; i++ {
		v, err := strconv.ParseInt(f[i], 10, 64)
		if err != nil {
			return Entry{}, "", fmt.Errorf("field %d %q is not an integer", i+1, f[i])
		}
		n[i] = v
	}
	if f[4] == "" {
		return Entry{}, "", fmt.Errorf("empty relpath")
	}
	return Entry{Size: n[0], LocalMtime: n[1], RemoteID: n[2], RemoteMtime: n[3]}, f[4], nil
}

// Save writes the manifest to path atomically (temp file in the same directory,
// then rename), creating the parent directory if needed. Entries are written in
// sorted path order for stable, diffable output. The file and its directory are
// private to the user: the manifest lists every synced path.
func (m *Manifest) Save(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("manifest: mkdir %s: %w", dir, err)
	}
	// MkdirAll and O_CREATE keep the mode of what already exists: tighten a
	// directory made by an older version and drop a temp file left by a crash.
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("manifest: chmod %s: %w", dir, err)
	}

	data := []byte(formatHeader + "\n")
	for _, rel := range m.sortedKeys() {
		e := m.entries[rel]
		data = fmt.Appendf(data, "%d\t%d\t%d\t%d\t%s\n", e.Size, e.LocalMtime, e.RemoteID, e.RemoteMtime, rel)
	}

	tmp := path + ".tmp"
	_ = os.Remove(tmp)
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("manifest: create temp: %w", err)
	}
	if _, err := out.Write(data); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("manifest: write: %w", err)
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("manifest: close temp: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("manifest: rename: %w", err)
	}
	return nil
}

// sortedKeys returns the entry paths in lexical order.
func (m *Manifest) sortedKeys() []string {
	keys := make([]string, 0, len(m.entries))
	for k := range m.entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
