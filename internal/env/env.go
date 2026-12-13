// Package env reads service configuration from environment variables.
// Every SpectraNode service is configured 12-factor style so the same
// binary runs unchanged under docker compose, an LXC, or a bare Pi.
package env

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// String returns the value of key, or def when unset or empty.
func String(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

// Require returns the value of key or an error naming the missing variable.
func Require(key string) (string, error) {
	v := String(key, "")
	if v == "" {
		return "", fmt.Errorf("required environment variable %s is not set", key)
	}
	return v, nil
}

// Float parses key as a float64.
func Float(key string, def float64) (float64, error) {
	v := String(key, "")
	if v == "" {
		return def, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return f, nil
}

// Int parses key as an int.
func Int(key string, def int) (int, error) {
	v := String(key, "")
	if v == "" {
		return def, nil
	}
	i, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return i, nil
}

// Bool parses key as a bool (1/0, true/false, yes/no, on/off).
func Bool(key string, def bool) (bool, error) {
	switch strings.ToLower(String(key, "")) {
	case "":
		return def, nil
	case "1", "true", "yes", "on":
		return true, nil
	case "0", "false", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("%s: not a boolean: %q", key, os.Getenv(key))
	}
}

// Duration parses key with time.ParseDuration (e.g. "90s", "12h").
func Duration(key string, def time.Duration) (time.Duration, error) {
	v := String(key, "")
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", key, err)
	}
	return d, nil
}

// List splits key on commas, trimming blanks; def is used when unset.
func List(key string, def []string) []string {
	v := String(key, "")
	if v == "" {
		return def
	}
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Errors collects parse errors so a service can report every bad
// variable at once instead of failing on the first.
type Errors []error

func (e *Errors) Add(err error) {
	if err != nil {
		*e = append(*e, err)
	}
}

func (e Errors) Err() error {
	if len(e) == 0 {
		return nil
	}
	msgs := make([]string, len(e))
	for i, err := range e {
		msgs[i] = err.Error()
	}
	return fmt.Errorf("configuration: %s", strings.Join(msgs, "; "))
}
