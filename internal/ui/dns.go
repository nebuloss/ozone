package ui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/agentcmd"
	"github.com/nebuloss/ozone/internal/live"
	"github.com/nebuloss/ozone/internal/store"
)

// --- DNS: settings, zones, DNS servers, groups of static records

type nameJSON struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Value string `json:"value"`
	Site  bool   `json:"site"` // always true: a zone's names are its sites'
}

type zoneJSON struct {
	Suffix string     `json:"suffix"`
	Mode   string     `json:"mode"`
	Names  []nameJSON `json:"names"` // its sites
}

// groupRecordJSON is a record as its group lists it.
type groupRecordJSON struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Type  string `json:"type"`
	Value string `json:"value"`
}

type recordGroupJSON struct {
	ID      int64             `json:"id"`
	Name    string            `json:"name"`
	Records []groupRecordJSON `json:"records"`
}

type recordJSON struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Value   string `json:"value"`
	GroupID int64  `json:"group_id"`
}

type upstreamJSON struct {
	Proto      string `json:"proto"`
	Addr       string `json:"addr"`
	ServerName string `json:"server_name"`
}

type serverJSON struct {
	ID         int64          `json:"id"`
	Name       string         `json:"name"`
	Upstreams  []upstreamJSON `json:"upstreams"`
	Names      []string       `json:"names"`
	Except     []string       `json:"except"`
	Reject     []string       `json:"reject"`
	NoFallback bool           `json:"no_fallback"`
	Position   int            `json:"position"`
}

type dnsJSON struct {
	Enabled bool     `json:"enabled"`
	Listen  []string `json:"listen"` // as set; empty: the agent's address
	Allow   []string `json:"allow"`
	// RateLimit: queries a second per client; 0 is no limit.
	RateLimit int               `json:"rate_limit"`
	Zones     []zoneJSON        `json:"zones"`
	Groups    []recordGroupJSON `json:"groups"`
	Records   []recordJSON      `json:"records"`
	Servers   []serverJSON      `json:"servers"`
}

func serverOf(x store.Server) serverJSON {
	out := serverJSON{
		ID: x.ID, Name: x.Name, Upstreams: []upstreamJSON{},
		Names: list(x.Names), Except: list(x.Except), Reject: list(x.Reject),
		NoFallback: x.NoFallback, Position: x.Position,
	}
	for _, u := range x.Upstreams {
		out.Upstreams = append(out.Upstreams, upstreamJSON{Proto: u.Proto, Addr: u.Addr, ServerName: u.ServerName})
	}
	return out
}

// dnsOf is the DNS page: the database's settings, servers, groups and
// records as set, and per zone the sites named under it.
func dnsOf(d *store.Data, c *agentcfg.Config) dnsJSON {
	out := dnsJSON{
		Enabled: d.DNS.Enabled, Listen: list(d.DNS.Listen), Allow: list(d.DNS.Allow), RateLimit: d.DNS.RateLimit,
		Zones: []zoneJSON{}, Groups: []recordGroupJSON{}, Records: []recordJSON{}, Servers: []serverJSON{},
	}
	qtype := "A"
	if strings.Contains(c.Address, ":") {
		qtype = "AAAA"
	}
	byZone := map[string]int{}
	for _, z := range c.Zones {
		byZone[z.Suffix] = len(out.Zones)
		out.Zones = append(out.Zones, zoneJSON{Suffix: z.Suffix, Mode: z.DNS, Names: []nameJSON{}})
	}
	for _, x := range c.Sites {
		if z, ok := c.ZoneOf(x.Name); ok {
			zz := &out.Zones[byZone[z.Suffix]]
			zz.Names = append(zz.Names, nameJSON{Name: x.Name, Type: qtype, Value: c.Address, Site: true})
		}
	}
	byGroup := map[int64]int{}
	for _, g := range d.Groups {
		byGroup[g.ID] = len(out.Groups)
		out.Groups = append(out.Groups, recordGroupJSON{ID: g.ID, Name: g.Name, Records: []groupRecordJSON{}})
	}
	for _, r := range d.Records {
		out.Records = append(out.Records, recordJSON{ID: r.ID, Name: r.Name, Type: r.Type, Value: r.Value, GroupID: r.GroupID})
		if i, ok := byGroup[r.GroupID]; ok {
			out.Groups[i].Records = append(out.Groups[i].Records, groupRecordJSON{ID: r.ID, Name: r.Name, Type: r.Type, Value: r.Value})
		}
	}
	for i := range out.Zones {
		names := out.Zones[i].Names
		sort.SliceStable(names, func(a, b int) bool { return names[a].Name < names[b].Name })
	}
	for _, x := range d.Servers {
		out.Servers = append(out.Servers, serverOf(x))
	}
	return out
}

func (s *Server) dns(w http.ResponseWriter, r *http.Request, _ *session) {
	_, d, c, ok := s.load(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, dnsOf(d, c))
}

// putDNSSettings switches DNS on or off and sets where it listens and
// whom it answers.
func (s *Server) putDNSSettings(w http.ResponseWriter, r *http.Request, se *session) {
	var in struct {
		Enabled bool     `json:"enabled"`
		Listen  []string `json:"listen"`
		Allow   []string `json:"allow"`
		// RateLimit is optional: absent, the current one is kept.
		RateLimit *int `json:"rate_limit"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	set := store.DNSSettings{Enabled: in.Enabled, Listen: clean(in.Listen, strings.TrimSpace), Allow: clean(in.Allow, strings.TrimSpace)}
	if in.RateLimit != nil {
		if *in.RateLimit < 0 || *in.RateLimit > 1000000 {
			writeError(w, http.StatusBadRequest, "the rate limit is queries a second per client, 0 for none")
			return
		}
		set.RateLimit = *in.RateLimit
	}
	if _, ok := s.commit(w, r, func(tx *store.Tx) error {
		// The current rate limit as this change sees it.
		if in.RateLimit == nil {
			d, err := tx.Data(r.Context())
			if err != nil {
				return err
			}
			set.RateLimit = d.DNS.RateLimit
		}
		return tx.SetDNS(r.Context(), set)
	}, nil); !ok {
		return
	}
	s.logChange(r, se, "DNS settings saved", "enabled", set.Enabled, "listen", set.Listen, "allow", set.Allow, "rate_limit", set.RateLimit)
	// The page as it now is.
	s.dns(w, r, se)
}

type serverIn struct {
	Name       string         `json:"name"`
	Upstreams  []upstreamJSON `json:"upstreams"`
	Names      []string       `json:"names"`
	Except     []string       `json:"except"`
	Reject     []string       `json:"reject"`
	NoFallback bool           `json:"no_fallback"`
	Position   *int           `json:"position"`
}

func (in serverIn) server() (store.Server, int, error) {
	x := store.Server{
		Name:       strings.TrimSpace(in.Name),
		Names:      clean(in.Names, agentcfg.Name),
		Except:     clean(in.Except, agentcfg.Name),
		Reject:     clean(in.Reject, strings.TrimSpace),
		NoFallback: in.NoFallback,
	}
	if x.Name == "" {
		return x, 0, bad("a DNS server needs a name")
	}
	if len(in.Upstreams) == 0 {
		return x, 0, bad("a DNS server needs at least one upstream")
	}
	for i, u := range in.Upstreams {
		up := agentcfg.CleanUpstream(store.Upstream{Proto: u.Proto, Addr: u.Addr, ServerName: u.ServerName})
		if up.Proto != "udp" && up.Proto != "tcp" && up.Proto != "tls" {
			return x, 0, bad("upstream %d: proto %q (want udp, tcp or tls)", i+1, u.Proto)
		}
		if up.Addr == "" {
			return x, 0, bad("upstream %d: an address is required", i+1)
		}
		x.Upstreams = append(x.Upstreams, up)
	}
	at := -1
	if in.Position != nil {
		if *in.Position < 0 {
			return x, 0, bad("position must be 0 or more")
		}
		at = *in.Position
	}
	return x, at, nil
}

// saveServer adds a DNS server (POST) or changes one (PUT). A position
// moves it there (0 first); without one, a new server goes last and an
// edited one stays where it is.
func (s *Server) saveServer(w http.ResponseWriter, r *http.Request, se *session) {
	var in serverIn
	if !readJSON(w, r, &in) {
		return
	}
	var id int64
	if _, ok := s.commit(w, r, func(tx *store.Tx) error {
		x, at, err := in.server()
		if err != nil {
			return err
		}
		id, err = addOrUpdate(r,
			func() (int64, error) { return tx.AddServer(r.Context(), x, at) },
			func(id int64) error { return tx.UpdateServer(r.Context(), id, x, at) })
		return err
	}, nil); !ok {
		return
	}
	s.logChange(r, se, "DNS server saved", "id", id, "server", strings.TrimSpace(in.Name), "names", in.Names, "upstreams", len(in.Upstreams))
	if _, d, c, ok := s.load(w, r); ok {
		writeFound(w, dnsOf(d, c).Servers, func(x serverJSON) bool { return x.ID == id }, "no such DNS server")
	}
}

func (s *Server) deleteServer(w http.ResponseWriter, r *http.Request, se *session) {
	s.deleteByID(w, r, se, "DNS server removed", func(d *store.Data, id int64) string {
		for _, x := range d.Servers {
			if x.ID == id {
				return x.Name
			}
		}
		return ""
	}, (*store.Tx).DeleteServer)
}

// saveZone adds a zone (POST) or changes one (PUT): its suffix and mode.
func (s *Server) saveZone(w http.ResponseWriter, r *http.Request, se *session) {
	var in struct {
		Suffix string `json:"suffix"`
		Mode   string `json:"mode"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	z := agentcfg.CleanZone(store.Zone{Suffix: in.Suffix, Mode: in.Mode})
	orig := agentcfg.Name(r.PathValue("suffix"))
	if _, ok := s.commit(w, r, func(tx *store.Tx) error {
		switch {
		case z.Suffix == "":
			return bad("a zone needs a suffix")
		case z.Mode != agentcfg.DNSAuthoritative && z.Mode != agentcfg.DNSExplicit && z.Mode != agentcfg.DNSNone:
			return bad("mode %q (want authoritative, explicit or none)", in.Mode)
		}
		if orig == "" {
			return tx.AddZone(r.Context(), z)
		}
		return tx.UpdateZone(r.Context(), orig, z)
	}, nil, live.Sites); !ok {
		return
	}
	s.logChange(r, se, "zone saved", "zone", z.Suffix, "mode", z.Mode, "was", orig)
	if _, d, c, ok := s.load(w, r); ok {
		writeFound(w, dnsOf(d, c).Zones, func(j zoneJSON) bool { return j.Suffix == z.Suffix }, "no such zone")
	}
}

func zoneNamed(d *store.Data, suffix string) (store.Zone, bool) {
	for _, z := range d.Zones {
		if z.Suffix == suffix {
			return z, true
		}
	}
	return store.Zone{}, false
}

// deleteZone removes a zone, unless sites are still named under it (409).
func (s *Server) deleteZone(w http.ResponseWriter, r *http.Request, se *session) {
	suffix := agentcfg.Name(r.PathValue("suffix"))
	f, err := agentcfg.LoadFile(s.cfg.ConfigPath)
	if err != nil {
		changeError(w, err)
		return
	}
	if _, ok := s.commit(w, r, func(tx *store.Tx) error {
		d, err := tx.Data(r.Context())
		if err != nil {
			return err
		}
		if _, ok := zoneNamed(d, suffix); !ok {
			return fmt.Errorf("zone %s: %w", suffix, store.ErrNotFound)
		}
		c := agentcfg.Merge(f, d)
		var sites []string
		for _, x := range c.Sites {
			if zz, ok := c.ZoneOf(x.Name); ok && zz.Suffix == suffix {
				sites = append(sites, x.Name)
			}
		}
		if len(sites) > 0 {
			return conflicts("zone %s still names sites (%s): remove them first", suffix, strings.Join(sites, ", "))
		}
		return tx.DeleteZone(r.Context(), suffix)
	}, nil, live.Sites); !ok {
		return
	}
	s.logChange(r, se, "zone removed", "zone", suffix)
	w.WriteHeader(http.StatusNoContent)
}

// saveGroup adds a group of records (POST) or renames one (PUT).
func (s *Server) saveGroup(w http.ResponseWriter, r *http.Request, se *session) {
	var in struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	name := strings.TrimSpace(in.Name)
	var id int64
	if _, ok := s.commit(w, r, func(tx *store.Tx) error {
		if name == "" {
			return bad("a group needs a name")
		}
		var err error
		id, err = addOrUpdate(r,
			func() (int64, error) { return tx.AddGroup(r.Context(), name) },
			func(id int64) error { return tx.UpdateGroup(r.Context(), id, name) })
		return err
	}, nil); !ok {
		return
	}
	s.logChange(r, se, "group saved", "id", id, "group", name)
	if _, d, c, ok := s.load(w, r); ok {
		writeFound(w, dnsOf(d, c).Groups, func(g recordGroupJSON) bool { return g.ID == id }, "no such group")
	}
}

// deleteGroup removes a group and its records.
func (s *Server) deleteGroup(w http.ResponseWriter, r *http.Request, se *session) {
	s.deleteByID(w, r, se, "group removed, with its records", func(d *store.Data, id int64) string {
		for _, g := range d.Groups {
			if g.ID == id {
				return g.Name
			}
		}
		return ""
	}, (*store.Tx).DeleteGroup)
}

// saveRecord adds a static record to a group (POST) or changes one (PUT,
// its group included).
func (s *Server) saveRecord(w http.ResponseWriter, r *http.Request, se *session) {
	var in struct {
		Name    string `json:"name"`
		Type    string `json:"type"`
		Value   string `json:"value"`
		GroupID int64  `json:"group_id"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	rec := store.Record{GroupID: in.GroupID, Name: agentcfg.Name(in.Name), Type: strings.ToUpper(strings.TrimSpace(in.Type)), Value: strings.TrimSpace(in.Value)}
	if rec.Type == "CNAME" {
		rec.Value = agentcfg.Name(rec.Value)
	}
	var id int64
	if _, ok := s.commit(w, r, func(tx *store.Tx) error {
		switch {
		case rec.Name == "" || rec.Value == "":
			return bad("a record needs a name and a value")
		case rec.Type != "A" && rec.Type != "AAAA" && rec.Type != "CNAME":
			return bad("type %q (want A, AAAA or CNAME)", in.Type)
		case rec.GroupID == 0:
			return bad("group_id is required: the group the record is filed in")
		}
		d, err := tx.Data(r.Context())
		if err != nil {
			return err
		}
		known := false
		for _, g := range d.Groups {
			known = known || g.ID == rec.GroupID
		}
		if !known {
			return bad("no group %d", rec.GroupID)
		}
		id, err = addOrUpdate(r,
			func() (int64, error) { return tx.AddRecord(r.Context(), rec) },
			func(id int64) error { return tx.UpdateRecord(r.Context(), id, rec) })
		return err
	}, nil); !ok {
		return
	}
	s.logChange(r, se, "record saved", "id", id, "record", rec.Name, "type", rec.Type, "value", rec.Value, "group_id", rec.GroupID)
	writeJSON(w, http.StatusOK, recordJSON{ID: id, Name: rec.Name, Type: rec.Type, Value: rec.Value, GroupID: rec.GroupID})
}

func (s *Server) deleteRecord(w http.ResponseWriter, r *http.Request, se *session) {
	s.deleteByID(w, r, se, "record removed", func(d *store.Data, id int64) string {
		for _, x := range d.Records {
			if x.ID == id {
				return x.Name + " " + x.Type + " " + x.Value
			}
		}
		return ""
	}, (*store.Tx).DeleteRecord)
}

var lookupTypes = map[string]bool{"A": true, "AAAA": true, "CNAME": true, "TXT": true, "MX": true, "NS": true, "SOA": true, "PTR": true, "SRV": true}

// lookup asks the agent's own resolver, exactly as a client would be
// answered: owned names, servers, cache. With ?server=ID, it asks that
// DNS server directly instead, from the agent, whatever its names: the
// answer says whether it carries an address the server must not give.
func (s *Server) lookup(w http.ResponseWriter, r *http.Request, _ *session) {
	_, d, c, ok := s.load(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	name := strings.TrimSpace(q.Get("name"))
	qtype := strings.ToUpper(q.Get("type"))
	if qtype == "" {
		qtype = "A"
	}
	switch {
	case name == "":
		writeError(w, http.StatusBadRequest, "name is required")
		return
	case !lookupTypes[qtype]:
		writeError(w, http.StatusBadRequest, "unknown record type "+qtype)
		return
	}
	server := ""
	if v := q.Get("server"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "server must be a DNS server's id")
			return
		}
		for _, x := range d.Servers {
			if x.ID == id {
				server = x.Name
			}
		}
		if server == "" {
			writeError(w, http.StatusNotFound, "no such DNS server")
			return
		}
	}
	if c.DNS == nil {
		writeError(w, http.StatusConflict, "this agent serves no DNS")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	start := time.Now()
	ans, err := s.cfg.Lookup(ctx, c, server, name, qtype)
	if errors.Is(err, agentcmd.ErrUnknownServer) {
		writeError(w, http.StatusConflict, "the agent doesn't run DNS server "+server+" yet: apply the configuration")
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	if ans.Values == nil {
		ans.Values = []string{}
	}
	writeJSON(w, http.StatusOK, struct {
		*agentcmd.Answer
		Name   string `json:"name"`
		Type   string `json:"type"`
		TookMs int64  `json:"took_ms"`
	}{ans, name, qtype, time.Since(start).Milliseconds()})
}
