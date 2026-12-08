package agentcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/store"
)

// Import moves config.yaml's legacy sections (zones, dns, sites,
// proxy_protocol) into the database it names, then removes them from the
// file, keeping the rest of it as written. The database must hold no
// configuration yet, or exactly that one (an import cut short is run
// again). Nothing is written unless the merged configuration validates.
func Import(ctx context.Context, path string, out io.Writer) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	f, err := agentcfg.LoadFile(path)
	if err != nil {
		return err
	}
	sections := f.Legacy.Sections()
	if len(sections) == 0 {
		fmt.Fprintf(out, "%s has no zones, dns, sites or proxy_protocol: nothing to import\n", path)
		return importAccount(ctx, f, out)
	}
	d := f.Legacy.Data()
	if err := agentcfg.Merge(f, d).Validate(); err != nil {
		return fmt.Errorf("%s doesn't validate, nothing imported:\n%w", path, err)
	}
	s, err := store.Open(ctx, f.DatabasePath())
	if err != nil {
		return err
	}
	defer s.Close()
	cur, err := s.Data(ctx)
	if err != nil {
		return err
	}
	switch {
	case cur.Empty():
		if err := s.Update(ctx, func(tx *store.Tx) error { return tx.Import(ctx, d) }); err != nil {
			return fmt.Errorf("importing into %s: %w", s.Path(), err)
		}
		fmt.Fprintf(out, "imported into %s: %d zone(s), %d DNS server(s), %d record(s) in %d group(s), %d site(s)\n",
			s.Path(), len(d.Zones), len(d.Servers), len(d.Records), len(d.Groups), len(d.Sites))
		for _, x := range d.Servers {
			what := "default, position " + strconv.Itoa(x.Position+1)
			if len(x.Names) > 0 {
				what = strings.Join(x.Names, ", ")
			}
			fmt.Fprintf(out, "  DNS server %q: %s (rename it in the web UI)\n", x.Name, what)
		}
	case agentcfg.SameData(cur, d):
		fmt.Fprintf(out, "%s already holds this configuration\n", s.Path())
	default:
		return fmt.Errorf("%s already holds a different configuration: nothing imported (remove %s from %s by hand if the database is right)",
			s.Path(), strings.Join(sections, ", "), path)
	}
	stripped, err := agentcfg.StripLegacy(raw)
	if err != nil {
		return err
	}
	if err := agentcfg.WriteFile(path, stripped); err != nil {
		return fmt.Errorf("the database has the configuration, but %s can't be rewritten (remove %s from it by hand): %w", path, strings.Join(sections, ", "), err)
	}
	fmt.Fprintf(out, "removed %s from %s; next: ozone apply\n", strings.Join(sections, ", "), path)
	return importAccount(ctx, f, out)
}

// PasswordFile is where the web UI's account was before the database:
// ui.passwd next to config.yaml, "user:argon2id-hash".
const PasswordFile = "ui.passwd"

// importAccount moves ui.passwd into the database, when the database has
// no account yet: the same argon2id hash, so the same password. The file
// is removed once the database has it.
func importAccount(ctx context.Context, f *agentcfg.File, out io.Writer) error {
	path := filepath.Join(filepath.Dir(f.Path()), PasswordFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	user, hash, ok := strings.Cut(strings.TrimSpace(string(data)), ":")
	if !ok || !strings.HasPrefix(hash, "$argon2id$") {
		return fmt.Errorf("%s: want user:argon2id-hash", path)
	}
	s, err := store.Open(ctx, f.DatabasePath())
	if err != nil {
		return err
	}
	defer s.Close()
	switch err := s.CreateAdmin(ctx, user, hash); {
	case errors.Is(err, store.ErrAdminExists):
		fmt.Fprintf(out, "the database has an account already: %s not imported\n", path)
		return nil
	case err != nil:
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	fmt.Fprintf(out, "web UI account %s moved from %s into %s\n", user, path, s.Path())
	return nil
}
