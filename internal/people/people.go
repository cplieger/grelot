//go:build linux

// Package people says who may call: the person, by a sign-in, and each machine, by a key of its own. All of it is access's, and
// stands here in the one form that grelot has.
package people

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/cplieger/access"
	"github.com/cplieger/access/accessdb"
	"github.com/cplieger/access/accesswire"
	"github.com/cplieger/access/accesswire/signin"
	"github.com/cplieger/access/account"
	"github.com/cplieger/access/ratelimit"
	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/reachapi"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/grelot/internal/store"
)

const (
	// FileName is the name of the file that holds the person, the keys and the settings of the sign-in.
	FileName = store.PeopleName
	// Use is the one right there is: a key opens grelot, and nothing finer.
	Use = "use"

	// KeyPrefix begins every key of a machine, and 64 hexadecimal digits follow it.
	KeyPrefix = "grelot_"

	title = "grelot"
	// Holds is how many calls of one key can wait at once.
	Holds = 500
	// secondFactor seals what an authenticator app and the server share, and failures names who failed to sign in. A key of the
	// server that is lost ends both, and nothing else would hold on to them.
	secondFactor sealed.Label = "grelot second factor"
	failures     sealed.Label = "grelot failed sign-ins"
)

// Rights is all that a person or a key can be allowed.
func Rights() []account.Right {
	return []account.Right{{Name: Use, Label: "Use grelot", Allows: "Read and write everything that an agent can."}}
}

// Config is what [Open] builds on.
type Config struct {
	Settings *Settings
	DB       *sqlitestore.DB // the file of [Settings.File]
	// Key is the server's own, nil while its file is gone, or is that of another server, and something is sealed that only the right
	// one opens. Whoever has an authenticator app is asked for it then, and no code is right.
	Key *sealed.Sealer
	// Logger is slog.Default() when nil.
	Logger *slog.Logger
}

// Settings are those of the sign-in, before their file is open.
type Settings struct {
	set   *signin.Set
	reach *reachapi.Section // the proxies in front, a certificate from outside, and the names for monitoring
	db    atomic.Pointer[sqlitestore.DB]
	ports atomic.Pointer[httpserver.Ports]
	copy  atomic.Pointer[func(context.Context) bool]
	names atomic.Pointer[signin.Address]
	log   *slog.Logger
}

// NewSettings builds them. Those of one file belong to it alone.
func NewSettings(logger *slog.Logger) *Settings {
	s := &Settings{log: logger}
	if s.log == nil {
		s.log = slog.Default()
	}
	home := account.Locality{Forwarder: httpserver.NewForwarderCheck().IsForwarder, Copy: s.copyFound}
	var err error
	s.reach, err = reachapi.New(&reachapi.Config{
		Logger: logger,
		File: func() (*sqlitestore.DB, error) {
			if db := s.db.Load(); db != nil {
				return db, nil
			}
			return nil, sqlitestore.ErrClosed
		},
		Names: s.called,
		Save: httpwire.Access{ // as the sections beside it ask for
			Class: httpwire.Session, Schemes: []string{accesswire.SchemeSession}, Scope: access.RightOwner, PersonOnly: true, RecentAuth: httpwire.RecentFullSignIn,
		},
	})
	if err == nil {
		s.set, err = signin.New(signin.Config{
			App: store.App, Title: title, ReadRight: Use, Named: s.named, Logger: logger,
			Rules:    account.Rules{KeyPrefix: KeyPrefix, SetupTokenRequired: home.TokenRequired},
			Sections: []settings.Definition{s.reach.Definition()}, Rows: []settingsapi.Row{s.reach.Row()}, Landed: s.apply,
		})
	}
	if err != nil {
		panic(err) // what stands above does not fit, whatever is stored
	}
	return s
}

// File is the file that has to lie beside that of the store.
func (s *Settings) File() sqlitestore.File {
	return sqlitestore.File{Name: FileName, Parts: []sqlitestore.Part{accessdb.Part(), s.set.Part()}}
}

// AsksAlsoAtHome has the first setup need its code at home too while found says that somebody was here before, whose data a new
// person would have then.
func (s *Settings) AsksAlsoAtHome(found func(context.Context) bool) { s.copy.Store(&found) }

func (s *Settings) copyFound(ctx context.Context) bool {
	found := s.copy.Load()
	return found != nil && (*found)(ctx)
}

// People are the open accounts.
type People struct {
	*account.Service
	*Settings
	db   *sqlitestore.DB
	stop func()
	ends []func(context.Context) error
}

// Open opens the accounts in their file.
func Open(ctx context.Context, c Config) (*People, error) {
	p := &People{Settings: c.Settings, db: c.DB}
	p.Settings.db.Store(c.DB)
	var err error
	if p.stop, err = p.set.Open(ctx, c.DB); err != nil {
		return nil, err
	}
	if err = p.build(context.WithoutCancel(ctx), &c); err != nil {
		return nil, errors.Join(err, p.Close(context.WithoutCancel(ctx)))
	}
	return p, nil
}

func (p *People) build(ctx context.Context, c *Config) error {
	accounts := accessdb.New(c.DB)
	limits := ratelimit.DefaultConfig()
	limits.Logger = c.Logger
	limiter, err := ratelimit.New(ctx, limits)
	if err != nil {
		return err
	}
	p.ends = append(p.ends, limiter.Shutdown)
	hasher, err := access.NewHasher(access.HasherConfig{})
	if err != nil {
		return err
	}
	callers, err := access.New(account.AuthStore(accounts), access.Config{
		Cookie: access.CookieConfig{Name: "grelot_session"}, TimeoutSource: p.set.Timeouts, ActivityThrottle: time.Minute, MaxHolds: Holds,
		Realm: store.App, ClientAddr: p.client, Logger: c.Logger,
	})
	if err != nil {
		return err
	}
	factor, failed := account.TOTPConfig{Issuer: title, Away: c.Key == nil}, make([]byte, 32)
	if _, err = rand.Read(failed); c.Key != nil {
		_, codes, err1 := c.Key.MAC(secondFactor, nil)
		_, names, err2 := c.Key.MAC(failures, nil)
		if err = errors.Join(err1, err2); err == nil {
			failed = names
			factor.Sealer, err = access.NewSealer(codes)
		}
	}
	if err != nil {
		return err
	}
	p.Service, err = account.New(ctx, account.Config{
		Store: accounts, Policy: account.SingleOwnerPolicy{}, Rights: Rights(), Authenticator: callers, Hasher: hasher, Limiter: limiter,
		Rules: p.set.Rules, FirstOwner: p.set.FirstOwner(), TOTP: factor, FailureKey: failed, CleanupInterval: time.Hour, Logger: c.Logger,
	})
	if err == nil {
		p.ends = append(p.ends, p.Shutdown)
	}
	return err
}

// Rows are the calls for the settings of the sign-in and of these other sets.
func (p *People) Rows(others ...settingsapi.Set) (*httpwire.Adapter, error) {
	return p.set.Adapter(p.Service, others...)
}

// Accounts is the service of access, nil when the accounts are not open.
func (p *People) Accounts() *account.Service {
	if p == nil {
		return nil
	}
	return p.Service
}

// SetAddress saves the address that people open the server by, for a command on the server. It says what that takes from them.
func (p *People) SetAddress(ctx context.Context, address string) (account.RulesImpact, error) {
	return p.set.SetAddress(ctx, p.Service, address)
}

// AddProxy trusts one more proxy in front, for a command on the server. It answers the codes of what comes with that.
func (p *People) AddProxy(ctx context.Context, proxy string) (warns []errcode.Code, err error) {
	return p.reach.AddProxy(ctx, proxy)
}

// ResetReach forgets every proxy, the certificate from outside and the names for monitoring, for a person whom one of them shuts out.
func (p *People) ResetReach(ctx context.Context) error { return p.reach.Reset(ctx) }

// Inhabited says that somebody has an account.
func (p *People) Inhabited(ctx context.Context) (bool, error) {
	_, err := p.Owner(ctx)
	if errors.Is(err, account.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Keys are the numbers of all keys that there are, also of one that is paused. One that has run out is none.
func (p *People) Keys(ctx context.Context) ([]string, error) {
	all, err := p.AllAPIKeys(ctx, account.OutOfBand("machines"))
	there := []string{}
	for i := range all {
		if ends := all[i].Key.ExpiresAt; ends.IsZero() || time.Now().Before(ends) {
			there = append(there, strconv.FormatInt(all[i].Key.ID, 10))
		}
	}
	return there, err
}

// Logs writes what somebody does into the security log.
func (p *People) Logs(ctx context.Context, who access.Principal, kind, detail string) error {
	return p.db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := p.AppendLog(ctx, accessdb.In(tx), account.AppEntry{Kind: kind, Detail: detail, Actor: account.As(who)})
		return err
	})
}

// Conditions are what is wrong with the settings of the sign-in, and with what a login service says of people. unasked are the codes
// of which nobody can tell.
func (p *People) Conditions(ctx context.Context) (all []health.Condition, unasked []string, err error) {
	all, err1 := p.set.Conditions(ctx)
	if err1 != nil {
		unasked = settings.ConditionCodes().Names()
	}
	more, err2 := accesswire.Conditions(ctx, p.Service)
	if err2 != nil {
		unasked = append(unasked, accesswire.ConditionCodes().Names()...)
	}
	return append(all, more...), unasked, errors.Join(err1, err2)
}

// Close ends what the accounts do beside the calls. Their file stays open.
func (p *People) Close(ctx context.Context) (err error) {
	for len(p.ends) > 0 {
		last := len(p.ends) - 1
		err = errors.Join(err, p.ends[last](ctx))
		p.ends = p.ends[:last]
	}
	p.stop()
	return err
}

// called is what the server is called, by the settings that were read last.
func (s *Settings) called(context.Context) (public, aliases []string, err error) {
	names := s.names.Load()
	if names == nil {
		return nil, nil, sqlitestore.ErrClosed
	}
	if names.Address != "" {
		public = []string{string(names.Address)}
	}
	for _, name := range names.Aliases {
		aliases = append(aliases, string(name))
	}
	return public, aliases, nil
}

// OpenPorts opens the ports of the server by what is saved. They go by what a person saves from then on.
func (s *Settings) OpenPorts(ctx context.Context, c *httpserver.PortsConfig) (*httpserver.Ports, error) {
	ports, err := s.reach.OpenPorts(ctx, c)
	if err == nil {
		s.ports.Store(ports)
	}
	return ports, err
}

// named runs inside a save, so the certificate for new names is made beside it.
func (s *Settings) named(names signin.Address) {
	s.names.Store(&names)
	go func() {
		if err := s.apply(context.Background()); err != nil {
			s.log.Error("names.apply.failed", "error", err.Error())
		}
	}()
}

// apply has the ports go by what is saved now.
func (s *Settings) apply(ctx context.Context) error {
	if s.ports.Load() == nil {
		return nil // they open with it
	}
	return s.reach.Apply(ctx)
}

// OfPorts are what is wrong with the certificates and the names of the server.
func (s *Settings) OfPorts() []health.Condition {
	ports := s.ports.Load()
	if ports == nil {
		return nil
	}
	return ports.Conditions()
}

// Visitor is the address that a call comes from, behind a proxy that is trusted that of whoever called the proxy.
func (s *Settings) Visitor(r *http.Request) string { return s.from(r).IP.String() }

func (s *Settings) from(r *http.Request) httpserver.ClientResolution {
	var trusted []netip.Prefix
	if ports := s.ports.Load(); ports != nil {
		trusted = ports.TrustedProxies().Live()
	}
	return httpserver.ResolveClient(r, trusted...)
}

// client is where a call comes from, as access wants to know it.
func (s *Settings) client(r *http.Request) access.ClientAddr {
	from := s.from(r)
	c := access.ClientAddr{Peer: from.Peer, Secure: r.TLS != nil}
	switch {
	case from.Forwarded:
		c.Forwarded, c.Secure = from.IP, from.ForwardedHTTPS
	case from.PeerTrusted && from.ForwardingSeen:
		c.Secure = from.ForwardedHTTPS
	case from.PeerTrusted: // a neighbour of the proxy, that calls for itself
	case !from.UntrustedForwarding && !from.ForwardingSeen:
		c.Direct = true
	}
	return c
}
