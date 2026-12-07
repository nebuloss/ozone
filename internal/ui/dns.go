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

// writeDNS answers a DNS change with the page as it now is.
func (s *Server) writeDNS(w http.ResponseWriter, r *http.Request) {
	if _, d, c, ok := s.load(w, r); ok {
		writeJSON(w, http.StatusOK, dnsOf(d, c))
	}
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
	} else if d, err := s.cfg.Store.Data(r.Context()); err == nil {
		set.RateLimit = d.DNS.RateLimit
	} else {
		set.RateLimit = store.DefaultDNSRateLimit
	}
	if _, err := s.change(r.Context(), func(tx *store.Tx) error { return tx.SetDNS(r.Context(), set) }, nil); err != nil {
		changeError(w, err)
		return
	}
	s.cfg.Logger.Info("DNS settings saved", "user", se.user, "enabled", in.Enabled)
	s.writeDNS(w, r)
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, bad("%q is not an id", r.PathValue("id"))
	}
	return id, nil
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
		p := strings.ToLower(strings.TrimSpace(u.Proto))
		if p == "" {
			p = "udp"
		}
		if p != "udp" && p != "tcp" && p != "tls" {
			return x, 0, bad("upstream %d: proto %q (want udp, tcp or tls)", i+1, u.Proto)
		}
		if strings.TrimSpace(u.Addr) == "" {
			return x, 0, bad("upstream %d: an address is required", i+1)
		}
		x.Upstreams = append(x.Upstreams, store.Upstream{Proto: p, Addr: strings.TrimSpace(u.Addr), ServerName: strings.TrimSpace(u.ServerName)})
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
	_, err := s.change(r.Context(), func(tx *store.Tx) error {
		x, at, err := in.server()
		if err != nil {
			return err
		}
		if r.PathValue("id") == "" {
			id, err = tx.AddServer(r.Context(), x, at)
			return err
		}
		if id, err = pathID(r); err != nil {
			return err
		}
		return tx.UpdateServer(r.Context(), id, x, at)
	}, nil)
	if err != nil {
		changeError(w, err)
		return
	}
	s.cfg.Logger.Info("DNS server saved", "user", se.user, "server", in.Name)
	s.writeServer(w, r, id)
}

func (s *Server) writeServer(w http.ResponseWriter, r *http.Request, id int64) {
	_, d, _, ok := s.load(w, r)
	if !ok {
		return
	}
	for _, x := range d.Servers {
		if x.ID == id {
			writeJSON(w, http.StatusOK, serverOf(x))
			return
		}
	}
	writeError(w, http.StatusNotFound, "no such DNS server")
}

func (s *Server) deleteServer(w http.ResponseWriter, r *http.Request, se *session) {
	_, err := s.change(r.Context(), func(tx *store.Tx) error {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		return tx.DeleteServer(r.Context(), id)
	}, nil)
	if err != nil {
		changeError(w, err)
		return
	}
	s.cfg.Logger.Info("DNS server removed", "user", se.user, "id", r.PathValue("id"))
	w.WriteHeader(http.StatusNoContent)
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
	z := store.Zone{Suffix: agentcfg.Name(in.Suffix), Mode: strings.ToLower(strings.TrimSpace(in.Mode))}
	if z.Mode == "" {
		z.Mode = agentcfg.DNSAuthoritative
	}
	orig := agentcfg.Name(r.PathValue("suffix"))
	_, err := s.change(r.Context(), func(tx *store.Tx) error {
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
	}, nil, live.Sites)
	if err != nil {
		changeError(w, err)
		return
	}
	s.cfg.Logger.Info("zone saved", "user", se.user, "zone", z.Suffix)
	_, d, c, ok := s.load(w, r)
	if !ok {
		return
	}
	for _, j := range dnsOf(d, c).Zones {
		if j.Suffix == z.Suffix {
			writeJSON(w, http.StatusOK, j)
			return
		}
	}
	writeError(w, http.StatusNotFound, "no such zone")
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
	_, err = s.change(r.Context(), func(tx *store.Tx) error {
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
	}, nil, live.Sites)
	if err != nil {
		changeError(w, err)
		return
	}
	s.cfg.Logger.Info("zone removed", "user", se.user, "zone", suffix)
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
	_, err := s.change(r.Context(), func(tx *store.Tx) error {
		if name == "" {
			return bad("a group needs a name")
		}
		var err error
		if r.PathValue("id") == "" {
			id, err = tx.AddGroup(r.Context(), name)
			return err
		}
		if id, err = pathID(r); err != nil {
			return err
		}
		return tx.UpdateGroup(r.Context(), id, name)
	}, nil)
	if err != nil {
		changeError(w, err)
		return
	}
	s.cfg.Logger.Info("group saved", "user", se.user, "group", name)
	_, d, c, ok := s.load(w, r)
	if !ok {
		return
	}
	for _, g := range dnsOf(d, c).Groups {
		if g.ID == id {
			writeJSON(w, http.StatusOK, g)
			return
		}
	}
	writeError(w, http.StatusNotFound, "no such group")
}

// deleteGroup removes a group and its records.
func (s *Server) deleteGroup(w http.ResponseWriter, r *http.Request, se *session) {
	_, err := s.change(r.Context(), func(tx *store.Tx) error {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		return tx.DeleteGroup(r.Context(), id)
	}, nil)
	if err != nil {
		changeError(w, err)
		return
	}
	s.cfg.Logger.Info("group removed, with its records", "user", se.user, "id", r.PathValue("id"))
	w.WriteHeader(http.StatusNoContent)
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
	_, err := s.change(r.Context(), func(tx *store.Tx) error {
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
		if r.PathValue("id") == "" {
			id, err = tx.AddRecord(r.Context(), rec)
			return err
		}
		if id, err = pathID(r); err != nil {
			return err
		}
		return tx.UpdateRecord(r.Context(), id, rec)
	}, nil)
	if err != nil {
		changeError(w, err)
		return
	}
	s.cfg.Logger.Info("record saved", "user", se.user, "record", rec.Name)
	writeJSON(w, http.StatusOK, recordJSON{ID: id, Name: rec.Name, Type: rec.Type, Value: rec.Value, GroupID: rec.GroupID})
}

func (s *Server) deleteRecord(w http.ResponseWriter, r *http.Request, se *session) {
	_, err := s.change(r.Context(), func(tx *store.Tx) error {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		return tx.DeleteRecord(r.Context(), id)
	}, nil)
	if err != nil {
		changeError(w, err)
		return
	}
	s.cfg.Logger.Info("record removed", "user", se.user, "id", r.PathValue("id"))
	w.WriteHeader(http.StatusNoContent)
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
