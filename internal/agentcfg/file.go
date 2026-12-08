package agentcfg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v3"

	"github.com/nebuloss/ozone/internal/store"
)

// File is config.yaml: what provisioning owns. The web UI shows it and
// never writes it.
type File struct {
	// Name identifies the agent in logs and status output.
	Name string `yaml:"name"`
	// Address is where the sites are served, and the address their DNS
	// names resolve to.
	Address string `yaml:"address"`
	// AdminListen is Caddy's local admin endpoint. Default
	// localhost:2019.
	AdminListen string `yaml:"admin_listen,omitempty"`
	// Database is the database's path, relative to this file's
	// directory unless absolute. Default /var/lib/ozone/ozone.db.
	Database string `yaml:"database,omitempty"`
	// Certificates the sites can use: files written by Certimate,
	// bind-mounted by provisioning.
	Certificates []*Certificate `yaml:"certificates,omitempty"`
	// UI publishes the web UI as one of the agent's sites.
	UI *UI `yaml:"ui,omitempty"`

	// The sections config.yaml held before the database: ozone import
	// moves them there.
	Legacy `yaml:",inline"`

	path string
}

// Path is the file's path ("" when parsed from bytes).
func (f *File) Path() string { return f.path }

// DatabasePath is where the database is.
func (f *File) DatabasePath() string {
	p := f.Database
	if p == "" {
		return store.DefaultPath
	}
	if !filepath.IsAbs(p) && f.path != "" {
		p = filepath.Join(filepath.Dir(f.path), p)
	}
	return p
}

// LoadFile reads config.yaml strictly.
func LoadFile(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f, err := ParseFile(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	f.path = path
	return f, nil
}

// ParseFile reads config.yaml strictly: an unknown key is an error.
func ParseFile(data []byte) (*File, error) {
	var f File
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("empty file")
		}
		return nil, err
	}
	return &f, nil
}

// ReadData reads the database at path, read-only. No database yet is an
// empty one.
func ReadData(ctx context.Context, path string) (*store.Data, error) {
	s, err := store.OpenReadOnly(ctx, path)
	if errors.Is(err, store.ErrNoDatabase) {
		return &store.Data{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer s.Close()
	return s.Data(ctx)
}

// Load reads config.yaml and the database it names (read-only), merges
// and validates them: the configuration `ozone check`, `apply` and
// `status` work on.
func Load(path string) (*Config, error) {
	f, err := LoadFile(path)
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	d, err := ReadData(ctx, f.DatabasePath())
	if err != nil {
		return nil, err
	}
	return Build(f, d)
}

// Build merges config.yaml and the database's data and validates the
// result.
func Build(f *File, d *store.Data) (*Config, error) {
	if err := CheckSources(f, d); err != nil {
		return nil, err
	}
	c := Merge(f, d)
	if err := c.Validate(); err != nil {
		if d.Empty() {
			err = fmt.Errorf("%w\n(the database %s holds no configuration yet: run `ozone import`, or set the agent up in the web UI)", err, f.DatabasePath())
		}
		return nil, err
	}
	return c, nil
}
