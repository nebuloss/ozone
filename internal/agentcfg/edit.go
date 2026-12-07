package agentcfg

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"

	"go.yaml.in/yaml/v3"
)

/*
 * `ozone import` removes the sections it moved into the database from
 * config.yaml, and keeps the rest as written: its comments, its key order
 * and its spacing. The file is edited as a tree of YAML nodes, then
 * written back with the lines the edit didn't change taken from the
 * original text, so even their spacing (aligned comments, blank lines)
 * survives.
 */

// Doc is a configuration file being edited.
type Doc struct {
	doc    *yaml.Node // the document
	root   *yaml.Node // its top-level mapping
	orig   []byte
	indent int
}

// ParseDoc reads a configuration file for editing. It only checks that
// it is a YAML mapping.
func ParseDoc(data []byte) (*Doc, error) {
	var n yaml.Node
	if err := yaml.Unmarshal(data, &n); err != nil {
		return nil, err
	}
	if n.Kind == 0 {
		n = yaml.Node{Kind: yaml.DocumentNode}
	}
	if n.Kind == yaml.DocumentNode && len(n.Content) == 0 {
		n.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	}
	if n.Kind != yaml.DocumentNode || len(n.Content) != 1 || n.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("the configuration is not a YAML mapping")
	}
	return &Doc{doc: &n, root: n.Content[0], orig: data, indent: detectIndent(n.Content[0])}, nil
}

// RemoveKeys removes the top-level keys given, with their comments, and
// reports whether there was any.
func (d *Doc) RemoveKeys(keys ...string) bool {
	drop := map[string]bool{}
	for _, k := range keys {
		drop[k] = true
	}
	removed := false
	var out []*yaml.Node
	for i := 0; i+1 < len(d.root.Content); i += 2 {
		k, v := d.root.Content[i], d.root.Content[i+1]
		if !drop[k.Value] {
			out = append(out, k, v)
			continue
		}
		removed = true
		// A comment below the section closes it, or opens what follows:
		// keep it, on the entry before.
		foot := strings.TrimPrefix(v.FootComment+"\n"+k.FootComment, "\n")
		foot = strings.TrimSuffix(foot, "\n")
		if foot != "" && len(out) > 0 {
			prev := out[len(out)-2]
			prev.FootComment = strings.TrimPrefix(prev.FootComment+"\n"+foot, "\n")
		}
	}
	d.root.Content = out
	return removed
}

// StripLegacy removes the sections `ozone import` moved into the database
// from config.yaml's text, keeping everything else as written.
func StripLegacy(data []byte) ([]byte, error) {
	d, err := ParseDoc(data)
	if err != nil {
		return nil, err
	}
	if !d.RemoveKeys(LegacyKeys...) {
		return data, nil
	}
	out, err := d.Bytes()
	if err != nil {
		return nil, err
	}
	// The blank lines around a removed section would pile up: keep one,
	// unless the file had more somewhere.
	if !bytes.Contains(data, []byte("\n\n\n")) {
		for bytes.Contains(out, []byte("\n\n\n")) {
			out = bytes.ReplaceAll(out, []byte("\n\n\n"), []byte("\n\n"))
		}
	}
	return out, nil
}

// Bytes is the edited file.
func (d *Doc) Bytes() ([]byte, error) {
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(d.indent)
	if err := enc.Encode(d.doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return keepLines(d.orig, b.Bytes()), nil
}

// detectIndent is the file's indentation, so the lines the encoder writes
// again match the original ones.
func detectIndent(root *yaml.Node) int {
	for i := 0; i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], root.Content[i+1]
		if v.Style&yaml.FlowStyle != 0 || len(v.Content) == 0 {
			continue
		}
		n := 0
		switch v.Kind {
		case yaml.MappingNode:
			n = v.Content[0].Column - k.Column
		case yaml.SequenceNode:
			n = v.Column - k.Column // the dash's column
		}
		if n >= 2 && n <= 8 {
			return n
		}
	}
	return 2
}

// keepLines takes back, from the original file, every line the encoder
// wrote again with only its spacing changed (comment alignment, a comment
// line's indentation), and the original blank lines between them. The
// result must mean the same as what the encoder wrote, or that is used.
func keepLines(orig, out []byte) []byte {
	if len(orig) == 0 {
		return out
	}
	a := strings.Split(strings.TrimSuffix(string(orig), "\n"), "\n")
	b := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	n, m := len(a), len(b)
	if n*m > 4<<20 {
		return out
	}
	ka, kb := make([]string, n), make([]string, m)
	for i, l := range a {
		ka[i] = lineKey(l)
	}
	for j, l := range b {
		kb[j] = lineKey(l)
	}
	// lcs[i][j]: the longest common subsequence of a[i:] and b[j:].
	lcs := make([][]int32, n+1)
	for i := range lcs {
		lcs[i] = make([]int32, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if ka[i] == kb[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var res, blanks []string
	for i, j := 0, 0; i < n || j < m; {
		switch {
		case i < n && j < m && ka[i] == kb[j]:
			res = append(append(res, blanks...), a[i])
			blanks = nil
			i, j = i+1, j+1
		case j < m && (i == n || lcs[i][j+1] >= lcs[i+1][j]):
			res = append(res, b[j])
			j++
		default:
			if ka[i] == "" {
				blanks = append(blanks, a[i])
			}
			i++
		}
	}
	res = append(res, blanks...)
	merged := []byte(strings.Join(res, "\n") + "\n")
	var x, y any
	if yaml.Unmarshal(out, &x) != nil || yaml.Unmarshal(merged, &y) != nil || !reflect.DeepEqual(x, y) {
		return out
	}
	return merged
}

// lineKey is a line without the spacing the encoder doesn't keep.
func lineKey(l string) string {
	l = strings.TrimRight(l, " \t\r")
	if t := strings.TrimLeft(l, " \t"); t == "" || t[0] == '#' {
		return t
	}
	code, comment := splitComment(l)
	if comment == "" {
		return code
	}
	return strings.TrimRight(code, " \t") + " " + comment
}

// splitComment cuts a line before its comment: a # outside quotes, at the
// start or after a space.
func splitComment(l string) (string, string) {
	var quote byte
	for i := 0; i < len(l); i++ {
		c := l[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case (c == '"' || c == '\'') && (i == 0 || strings.IndexByte(" \t[{,:", l[i-1]) >= 0):
			quote = c
		case c == '#' && (i == 0 || l[i-1] == ' ' || l[i-1] == '\t'):
			return l[:i], l[i:]
		}
	}
	return l, ""
}

// WriteFile replaces the file at path with data: through a temporary file
// in the same directory and a rename, so a reader never sees half a file,
// keeping the file's mode and, as far as allowed, its owner. If the
// directory can't take the temporary file, the file is rewritten in
// place.
func WriteFile(path string, data []byte) error {
	mode := os.FileMode(0o644)
	uid, gid := -1, -1
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
		if sys, ok := st.Sys().(*syscall.Stat_t); ok {
			uid, gid = int(sys.Uid), int(sys.Gid)
		}
	}
	if err := writeAtomic(path, data, mode, uid, gid); err == nil {
		return nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func writeAtomic(path string, data []byte, mode os.FileMode, uid, gid int) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if uid >= 0 && tmp.Chown(uid, gid) != nil {
		_ = tmp.Chown(-1, gid) // the group at least: the UI's user is in it
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
