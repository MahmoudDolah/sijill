// Package config loads sijill.yaml (SPEC §12). Every key can be overridden
// by an environment variable named SIJILL_ plus the key path in upper case,
// joined by underscores: proxy.listen is SIJILL_PROXY_LISTEN, and
// proxy.budget.max_calls is SIJILL_PROXY_BUDGET_MAX_CALLS. A list, such as
// scrub.extra_patterns, is a YAML list ('["a", "b"]') or one item per line.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Config mirrors sijill.yaml.
type Config struct {
	Store     Store     `yaml:"store"`
	Proxy     Proxy     `yaml:"proxy"`
	Admin     Admin     `yaml:"admin"`
	Projector Projector `yaml:"projector"`
	Scrub     Scrub     `yaml:"scrub"`
	Telemetry Telemetry `yaml:"telemetry"`
}

// Store is the store section.
type Store struct {
	Path string `yaml:"path"`
}

// Proxy is the proxy section (SPEC §8.1).
type Proxy struct {
	Listen      string `yaml:"listen"`
	Upstream    string `yaml:"upstream"`
	InjectTools bool   `yaml:"inject_tools"`
	InjectL0    bool   `yaml:"inject_l0"`
	L0MaxTokens int    `yaml:"l0_max_tokens"`
	Budget      Budget `yaml:"budget"`
	// QueueSize bounds the async write queue (§8.1.3). Not in the §12
	// example; an implementation detail with a default.
	QueueSize int `yaml:"queue_size"`
	// AllowedHosts are names, besides IP addresses and localhost, that
	// clients may use in the Host header (§8.1.8).
	AllowedHosts []string `yaml:"allowed_hosts"`
}

// Budget holds the per-turn memory limits (SPEC §6.8).
type Budget struct {
	MaxCalls        int     `yaml:"max_calls"`
	MaxResultTokens int     `yaml:"max_result_tokens"`
	MaxSeconds      float64 `yaml:"max_seconds"`
}

// Admin is the admin API section (SPEC §7.1).
type Admin struct {
	Listen       string   `yaml:"listen"`
	AllowedHosts []string `yaml:"allowed_hosts"`
	// Token, when set, is required as a bearer token on every admin request
	// (§8.1.8). Set it with SIJILL_ADMIN_TOKEN to keep it out of the file.
	Token string `yaml:"token"`
}

// Projector is the projector section (SPEC §9).
type Projector struct {
	Enabled   bool      `yaml:"enabled"`
	Summaries Summaries `yaml:"summaries"`
}

// Summaries configures model-derived summaries (SPEC §9.4).
type Summaries struct {
	Enabled     bool   `yaml:"enabled"`
	Endpoint    string `yaml:"endpoint"`
	Model       string `yaml:"model"`
	IdleMinutes int    `yaml:"idle_minutes"`
}

// Scrub adds secret patterns to the defaults (SPEC §11.1).
type Scrub struct {
	ExtraPatterns []string `yaml:"extra_patterns"`
}

// Telemetry configures OpenTelemetry export (SPEC §10).
type Telemetry struct {
	OTLPEndpoint string `yaml:"otlp_endpoint"`
}

// Default returns the §12 defaults. home is the user's home directory.
func Default(home string) Config {
	return Config{
		Store: Store{Path: filepath.Join(home, ".local", "share", "sijill", "sijill.db")},
		Proxy: Proxy{
			Listen: "127.0.0.1:8787", Upstream: "http://127.0.0.1:8080/v1",
			InjectTools: true, InjectL0: true, L0MaxTokens: 800,
			Budget:    Budget{MaxCalls: 8, MaxResultTokens: 12000, MaxSeconds: 10},
			QueueSize: 1024,
		},
		Admin:     Admin{Listen: "127.0.0.1:8788"},
		Projector: Projector{Enabled: true, Summaries: Summaries{Endpoint: "http://127.0.0.1:8080/v1", IdleMinutes: 15}},
	}
}

// Load reads the config file at path over the defaults, then applies
// SIJILL_* overrides from getenv. A missing file is an error only when
// required is true (the user named it). Unknown keys are errors, so a typo
// does not silently fall back to a default.
//
// store.path comes from SIJILL_STORE_PATH, else the file, else
// $XDG_DATA_HOME/sijill/sijill.db, else ~/.local/share/sijill/sijill.db.
// serve and every CLI command resolve it here, so they open the same store.
func Load(path string, required bool, home string, getenv func(string) string) (Config, error) {
	cfg, _, err := load(path, required, home, getenv)
	if err != nil {
		return Config{}, err
	}
	return cfg, cfg.validate()
}

// load is Load without the validation. It also returns the file's bytes,
// nil when there was no file.
func load(path string, required bool, home string, getenv func(string) string) (Config, []byte, error) {
	cfg := Default(home)
	cfg.Store.Path = ""           // filled below, so an unset path can fall back to XDG_DATA_HOME
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the config path is the user's choice
	switch {
	case errors.Is(err, fs.ErrNotExist) && !required:
		raw = nil
	case err != nil:
		return Config{}, nil, err
	default:
		dec := yaml.NewDecoder(bytes.NewReader(raw))
		dec.KnownFields(true)
		if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) { // an empty file decodes to EOF
			return Config{}, nil, fmt.Errorf("%s: %w", path, err)
		}
		if raw == nil {
			raw = []byte{} // an empty file was read: not the same as no file
		}
	}
	if err := applyEnv(reflect.ValueOf(&cfg).Elem(), "SIJILL", getenv); err != nil {
		return Config{}, nil, err
	}
	if cfg.Store.Path == "" {
		cfg.Store.Path = Default(home).Store.Path
		if d := getenv("XDG_DATA_HOME"); d != "" {
			cfg.Store.Path = filepath.Join(d, "sijill", "sijill.db")
		}
	}
	cfg.Store.Path = expandHome(cfg.Store.Path, home)
	return cfg, raw, nil
}

// applyEnv walks the struct by its yaml tags and sets any field whose
// environment variable is non-empty. Reflection keeps the variable names in
// step with the YAML keys without a hand-written table.
func applyEnv(v reflect.Value, prefix string, getenv func(string) string) error {
	t := v.Type()
	for i := range t.NumField() { // range over an int (Go 1.22+)
		f, fv := t.Field(i), v.Field(i)
		name := prefix + "_" + strings.ToUpper(strings.Split(f.Tag.Get("yaml"), ",")[0])
		if f.Type.Kind() == reflect.Struct {
			if err := applyEnv(fv, name, getenv); err != nil {
				return err
			}
			continue
		}
		val := getenv(name)
		if val == "" {
			continue
		}
		var err error
		switch f.Type.Kind() {
		case reflect.String:
			fv.SetString(val)
		case reflect.Bool:
			var b bool
			b, err = strconv.ParseBool(val)
			fv.SetBool(b)
		case reflect.Int:
			var n int64
			n, err = strconv.ParseInt(val, 10, 64)
			fv.SetInt(n)
		case reflect.Float64:
			var x float64
			x, err = strconv.ParseFloat(val, 64)
			fv.SetFloat(x)
		case reflect.Slice: // []string
			var list []string
			list, err = envList(val)
			fv.Set(reflect.ValueOf(list))
		}
		if err != nil {
			return fmt.Errorf("%s=%q: %w", name, val, err)
		}
	}
	return nil
}

// envList reads a list variable: a YAML (or JSON) list when it starts with
// "[", else one item per non-empty line. Not comma-separated: a pattern such
// as EMP-[0-9]{6,8} holds a comma.
func envList(val string) ([]string, error) {
	if strings.HasPrefix(strings.TrimSpace(val), "[") {
		var list []string
		if err := yaml.Unmarshal([]byte(val), &list); err != nil {
			return nil, err
		}
		return list, nil
	}
	var list []string
	for line := range strings.Lines(val) { // strings.Lines (Go 1.24) yields each line with its newline
		if line = strings.TrimRight(line, "\r\n"); line != "" {
			list = append(list, line)
		}
	}
	return list, nil
}

func expandHome(p, home string) string {
	if p == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return p
}

func (c Config) validate() error {
	var errs []error
	if c.Store.Path == "" {
		errs = append(errs, errors.New("store.path is empty"))
	}
	if c.Proxy.Listen == "" || c.Proxy.Upstream == "" {
		errs = append(errs, errors.New("proxy.listen and proxy.upstream are required"))
	}
	if c.Proxy.L0MaxTokens < 0 || c.Proxy.QueueSize < 1 {
		errs = append(errs, errors.New("proxy.l0_max_tokens must be >= 0 and proxy.queue_size >= 1"))
	}
	if b := c.Proxy.Budget; b.MaxCalls < 0 || b.MaxResultTokens < 0 || b.MaxSeconds < 0 {
		errs = append(errs, errors.New("proxy.budget values must be >= 0"))
	}
	if sm := c.Projector.Summaries; sm.Enabled && (sm.Endpoint == "" || sm.Model == "") {
		errs = append(errs, errors.New("projector.summaries.enabled needs projector.summaries.endpoint and .model"))
	}
	for i, expr := range c.Scrub.ExtraPatterns {
		if _, err := regexp.Compile(expr); err != nil {
			errs = append(errs, fmt.Errorf("scrub.extra_patterns[%d]: %w", i, err))
		}
	}
	// Checked only when summaries run, the one place it is read. 0 would read
	// as "summarize at once", but the summarizer takes 0 as its 15-minute default.
	if sm := c.Projector.Summaries; c.Projector.Enabled && sm.Enabled && sm.IdleMinutes < 1 {
		errs = append(errs, errors.New("projector.summaries.idle_minutes must be >= 1 when summaries are enabled"))
	}
	return errors.Join(errs...)
}
