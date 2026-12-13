package config

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Setting is one key's effective value and where it came from.
type Setting struct {
	Key    string `json:"key"`
	Value  any    `json:"value"`
	Source string `json:"source"` // "default", "file", or "env SIJILL_…"
}

// Report is what `sijill config check` prints: the effective value and
// source of every key, and what is wrong with them.
type Report struct {
	File     string    `json:"file"`     // the config file that was read, or ""
	Searched string    `json:"searched"` // the path looked for
	Settings []Setting `json:"settings"` // every key, in sijill.yaml order
	Errors   []string  `json:"errors"`   // invalid values
	Notes    []string  `json:"notes"`    // valid but worth knowing, such as a key this build ignores
}

// Explain loads the config as Load does and reports every key with its
// effective value and source. A file that cannot be read or holds an
// unknown key is an error; invalid values are listed in Report.Errors.
// admin.token is shown only as set or not.
func Explain(path string, required bool, home string, getenv func(string) string) (Report, error) {
	cfg, raw, err := load(path, required, home, getenv)
	if err != nil {
		return Report{}, err
	}
	rep := Report{Searched: path, Errors: []string{}, Notes: []string{}}
	fileKeys := map[string]bool{}
	if raw != nil {
		rep.File = path
		var tree map[string]any
		if err := yaml.Unmarshal(raw, &tree); err != nil {
			return Report{}, fmt.Errorf("%s: %w", path, err)
		}
		flatten(tree, "", fileKeys)
	}
	walk(reflect.ValueOf(cfg), "", "SIJILL", func(key, env string, v reflect.Value) {
		s := Setting{Key: key, Value: v.Interface(), Source: "default"}
		switch {
		case getenv(env) != "":
			s.Source = "env " + env
		case fileKeys[key]:
			s.Source = "file"
		case key == "store.path" && getenv("XDG_DATA_HOME") != "":
			s.Source = "default (XDG_DATA_HOME)"
		}
		if key == "admin.token" {
			s.Value = "(not set)"
			if cfg.Admin.Token != "" {
				s.Value = "(set)" // a secret: never printed
			}
		}
		rep.Settings = append(rep.Settings, s)
	})
	if cfg.Telemetry.OTLPEndpoint != "" {
		rep.Notes = append(rep.Notes, "telemetry.otlp_endpoint is ignored: telemetry export is not implemented in this version (SPEC §10)")
	}
	if err := cfg.validate(); err != nil {
		rep.Errors = strings.Split(err.Error(), "\n") // validate uses errors.Join, which puts one error per line
	}
	return rep, nil
}

// UnknownEnv returns the SIJILL_* variables in environ (KEY=value pairs,
// as os.Environ gives them) that name no config key, sorted. They are
// ignored, so each is most likely a typo.
func UnknownEnv(environ []string) []string {
	known := map[string]bool{"SIJILL_CONFIG": true}
	walk(reflect.ValueOf(Config{}), "", "SIJILL", func(_, env string, _ reflect.Value) { known[env] = true })
	var out []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "SIJILL_") && !known[name] {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// Keys returns every config key in sijill.yaml order, dotted.
func Keys() []string {
	var out []string
	walk(reflect.ValueOf(Config{}), "", "SIJILL", func(key, _ string, _ reflect.Value) { out = append(out, key) })
	return out
}

// walk calls fn for every leaf of the config struct with its dotted key
// and environment variable, following the yaml tags as applyEnv does.
func walk(v reflect.Value, key, env string, fn func(key, env string, v reflect.Value)) {
	t := v.Type()
	for i := range t.NumField() {
		name := strings.Split(t.Field(i).Tag.Get("yaml"), ",")[0]
		k, e := name, env+"_"+strings.ToUpper(name)
		if key != "" {
			k = key + "." + name
		}
		if t.Field(i).Type.Kind() == reflect.Struct {
			walk(v.Field(i), k, e, fn)
			continue
		}
		fn(k, e, v.Field(i))
	}
}

// flatten collects the dotted keys a YAML document sets. Lists and scalars
// are leaves; a null section sets nothing.
func flatten(tree map[string]any, prefix string, out map[string]bool) {
	for k, v := range tree {
		key := k
		if prefix != "" {
			key = prefix + "." + k
		}
		if sub, ok := v.(map[string]any); ok {
			flatten(sub, key, out)
			continue
		}
		if v != nil {
			out[key] = true
		}
	}
}
