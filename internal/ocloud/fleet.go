package ocloud

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sebrandon1/go-toolbox/yamlx"
)

// Hub is one registered O-Cloud hub. It references a kubeconfig; credentials
// are never copied into the fleet file.
type Hub struct {
	Name       string            `json:"name" yaml:"name"`
	Kubeconfig string            `json:"kubeconfig" yaml:"kubeconfig"`
	Context    string            `json:"context,omitempty" yaml:"context,omitempty"`
	CAFile     string            `json:"caFile,omitempty" yaml:"caFile,omitempty"`
	Labels     map[string]string `json:"labels,omitempty" yaml:"labels,omitempty"`
}

// Fleet is the on-disk hub registry.
type Fleet struct {
	Hubs []Hub `json:"hubs" yaml:"hubs"`
}

// DefaultFleetPath is $XDG_CONFIG_HOME/ocloud/fleet.yaml, or
// ~/.config/ocloud/fleet.yaml when XDG_CONFIG_HOME is unset.
func DefaultFleetPath() string {
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "ocloud", "fleet.yaml")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".config", "ocloud", "fleet.yaml")
	}
	return filepath.Join(home, ".config", "ocloud", "fleet.yaml")
}

// LoadFleet reads the registry. A missing file is an empty fleet.
func LoadFleet(path string) (*Fleet, error) {
	fleet := &Fleet{}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return fleet, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading fleet file: %w", err)
	}
	if info, err := os.Stat(path); err == nil && info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("fleet file %s has permissions %04o; use 0600", path, info.Mode().Perm())
	}
	if err := yamlx.Unmarshal(data, fleet); err != nil {
		return nil, fmt.Errorf("parsing fleet file: %w", err)
	}
	if fleet.Hubs == nil {
		fleet.Hubs = []Hub{}
	}
	if err := fleet.Validate(); err != nil {
		return nil, err
	}
	return fleet, nil
}

// Save writes the registry atomically with mode 0600.
func (f *Fleet) Save(path string) error {
	if err := f.Validate(); err != nil {
		return err
	}
	data, err := yamlx.Marshal(f)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".fleet-*.yaml")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// Validate checks names, required fields and duplicate entries.
func (f *Fleet) Validate() error {
	seen := map[string]bool{}
	for _, hub := range f.Hubs {
		if hub.Name == "" {
			return fmt.Errorf("fleet: hub name is required")
		}
		if seen[hub.Name] {
			return fmt.Errorf("fleet: duplicate hub %q", hub.Name)
		}
		seen[hub.Name] = true
		if hub.Kubeconfig == "" {
			return fmt.Errorf("fleet: hub %s: kubeconfig is required", hub.Name)
		}
	}
	return nil
}

// Add appends a hub, refusing duplicates.
func (f *Fleet) Add(hub Hub) error {
	if hub.Name == "" || hub.Kubeconfig == "" {
		return fmt.Errorf("hub name and kubeconfig are required")
	}
	for _, existing := range f.Hubs {
		if existing.Name == hub.Name {
			return fmt.Errorf("hub %q is already registered", hub.Name)
		}
	}
	f.Hubs = append(f.Hubs, hub)
	return nil
}

// Remove deletes a hub by name.
func (f *Fleet) Remove(name string) error {
	for i, hub := range f.Hubs {
		if hub.Name == name {
			f.Hubs = append(f.Hubs[:i], f.Hubs[i+1:]...)
			return nil
		}
	}
	return fmt.Errorf("hub %q is not registered", name)
}

// Get returns a hub by name.
func (f *Fleet) Get(name string) (Hub, bool) {
	for _, hub := range f.Hubs {
		if hub.Name == name {
			return hub, true
		}
	}
	return Hub{}, false
}

// Select returns hubs matching the selector, sorted by name.
func (f *Fleet) Select(selector string) ([]Hub, error) {
	parsed, err := ParseSelector(selector)
	if err != nil {
		return nil, err
	}
	var out []Hub
	for _, hub := range f.Hubs {
		if parsed.Matches(hub.Labels) {
			out = append(out, hub)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// ResolveHubPath expands ~ and resolves relative paths against the fleet file.
func ResolveHubPath(fleetPath, path string) string {
	if path == "" {
		return ""
	}
	if strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, path[2:])
		}
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(filepath.Dir(fleetPath), path)
	}
	return filepath.Clean(path)
}

// Selector is a parsed label selector.
type Selector struct {
	Requirements []Requirement
}

// Requirement is one label constraint.
type Requirement struct {
	Key    string
	Op     string
	Values []string
}

// ParseSelector parses comma-separated requirements. Supported forms are
// key=value, key==value, key!=value, key in (a,b), key notin (a,b), key and
// !key.
func ParseSelector(text string) (Selector, error) {
	var selector Selector
	parts, err := splitSelector(text)
	if err != nil {
		return selector, err
	}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		req, err := parseRequirement(part)
		if err != nil {
			return Selector{}, err
		}
		selector.Requirements = append(selector.Requirements, req)
	}
	return selector, nil
}

func splitSelector(text string) ([]string, error) {
	var parts []string
	depth, start := 0, 0
	for i, r := range text {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				return nil, fmt.Errorf("selector: unexpected )")
			}
		case ',':
			if depth == 0 {
				parts = append(parts, text[start:i])
				start = i + 1
			}
		}
	}
	if depth != 0 {
		return nil, fmt.Errorf("selector: unbalanced parentheses")
	}
	return append(parts, text[start:]), nil
}

func parseRequirement(text string) (Requirement, error) {
	switch {
	case strings.Contains(text, " notin "):
		return parseSetRequirement(text, " notin ", "notin")
	case strings.Contains(text, " in "):
		return parseSetRequirement(text, " in ", "in")
	case strings.Contains(text, "!="):
		key, value, _ := strings.Cut(text, "!=")
		return Requirement{Key: strings.TrimSpace(key), Op: "!=", Values: []string{strings.TrimSpace(value)}}, nil
	case strings.Contains(text, "=="):
		key, value, _ := strings.Cut(text, "==")
		return Requirement{Key: strings.TrimSpace(key), Op: "=", Values: []string{strings.TrimSpace(value)}}, nil
	case strings.Contains(text, "="):
		key, value, _ := strings.Cut(text, "=")
		return Requirement{Key: strings.TrimSpace(key), Op: "=", Values: []string{strings.TrimSpace(value)}}, nil
	case strings.HasPrefix(text, "!"):
		return Requirement{Key: strings.TrimSpace(text[1:]), Op: "!"}, nil
	default:
		return Requirement{Key: text, Op: "exists"}, nil
	}
}

func parseSetRequirement(text, token, op string) (Requirement, error) {
	key, rest, _ := strings.Cut(text, token)
	key = strings.TrimSpace(key)
	rest = strings.TrimSpace(rest)
	if key == "" || !strings.HasPrefix(rest, "(") || !strings.HasSuffix(rest, ")") {
		return Requirement{}, fmt.Errorf("selector: invalid %s expression %q", op, text)
	}
	inner := strings.TrimSpace(rest[1 : len(rest)-1])
	if inner == "" {
		return Requirement{}, fmt.Errorf("selector: %s set is empty", op)
	}
	var values []string
	for _, value := range strings.Split(inner, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			return Requirement{}, fmt.Errorf("selector: empty value in %q", text)
		}
		values = append(values, value)
	}
	return Requirement{Key: key, Op: op, Values: values}, nil
}

// Matches reports whether labels satisfy the selector.
func (s Selector) Matches(labels map[string]string) bool {
	for _, req := range s.Requirements {
		value, present := labels[req.Key]
		switch req.Op {
		case "=":
			if !present || value != req.Values[0] {
				return false
			}
		case "!=":
			if present && value == req.Values[0] {
				return false
			}
		case "in":
			if !present || !selectorContains(req.Values, value) {
				return false
			}
		case "notin":
			if present && selectorContains(req.Values, value) {
				return false
			}
		case "exists":
			if !present {
				return false
			}
		case "!":
			if present {
				return false
			}
		}
	}
	return true
}

func selectorContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// ParseLabels parses comma-separated key=value pairs.
func ParseLabels(text string) (map[string]string, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	labels := map[string]string{}
	for _, pair := range strings.Split(text, ",") {
		key, value, ok := strings.Cut(pair, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !ok || key == "" || value == "" {
			return nil, fmt.Errorf("label %q must be key=value", pair)
		}
		labels[key] = value
	}
	return labels, nil
}
