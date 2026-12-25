package waveshaper

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// ConfigPath is the config file, relative to the repository root. Its presence turns the
// feature on. It lives outside config/tillr/loops/ because those files declare audit cycles
// that must be closed, and a wave-shaper run owes nobody a close.
const ConfigPath = "config/tillr/wave-shaper.json"

// MinWallBudget is the floor set by the timeout ruling, so a session is never cut short.
const MinWallBudget = 45 * time.Minute

// Config is the validated wave-shaper configuration.
type Config struct {
	Interval     time.Duration // minimum time between attempts, before any backoff
	MinItems     int           // runnable items needed before a run is worth its cost
	MaxItems     int           // most items a snapshot carries
	CommitWindow int           // most recent first-parent trunk commits a snapshot carries
	HintTTL      time.Duration // how long a successful attempt's hints stay live
	WallBudget   time.Duration // how long one session may run
}

// DefaultConfig is the configuration every unset key takes.
func DefaultConfig() Config {
	return Config{
		Interval:     30 * time.Minute,
		MinItems:     5,
		MaxItems:     30,
		CommitWindow: 50,
		HintTTL:      2 * time.Hour,
		WallBudget:   MinWallBudget,
	}
}

type configFile struct {
	Interval     *string `json:"interval"`
	MinItems     *int    `json:"min_items"`
	MaxItems     *int    `json:"max_items"`
	CommitWindow *int    `json:"commit_window"`
	HintTTL      *string `json:"hint_ttl"`
	WallBudget   *string `json:"wall_budget"`
}

// LoadConfig reads the config file under root. A missing file means off with no error. An
// invalid file means off with the parse error, and it never stops the loop.
func LoadConfig(root string) (Config, bool, error) {
	raw, err := os.ReadFile(filepath.Join(root, ConfigPath))
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, false, nil
	}
	if err != nil {
		return Config{}, false, fmt.Errorf("reading %s: %w", ConfigPath, err)
	}
	cfg, err := ParseConfig(raw)
	if err != nil {
		return Config{}, false, err
	}
	return cfg, true, nil
}

// ParseConfig decodes and validates one config document. Unknown keys, a second document,
// a non-positive duration and an inconsistent range are all errors.
func ParseConfig(raw []byte) (Config, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var f configFile
	if err := dec.Decode(&f); err != nil {
		return Config{}, fmt.Errorf("wave-shaper config: %w", err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return Config{}, errors.New("wave-shaper config: more than one JSON document")
	}
	cfg := DefaultConfig()
	var err error
	if f.Interval != nil {
		if cfg.Interval, err = parsePositive("interval", *f.Interval); err != nil {
			return Config{}, err
		}
	}
	if f.HintTTL != nil {
		if cfg.HintTTL, err = parsePositive("hint_ttl", *f.HintTTL); err != nil {
			return Config{}, err
		}
	}
	if f.WallBudget != nil {
		if cfg.WallBudget, err = parsePositive("wall_budget", *f.WallBudget); err != nil {
			return Config{}, err
		}
	}
	if f.MinItems != nil {
		cfg.MinItems = *f.MinItems
	}
	if f.MaxItems != nil {
		cfg.MaxItems = *f.MaxItems
	}
	if f.CommitWindow != nil {
		cfg.CommitWindow = *f.CommitWindow
	}
	switch {
	case cfg.MinItems < 1:
		return Config{}, errors.New("wave-shaper config: min_items must be at least 1")
	case cfg.MaxItems < cfg.MinItems:
		return Config{}, errors.New("wave-shaper config: min_items is above max_items")
	case cfg.CommitWindow < 1:
		return Config{}, errors.New("wave-shaper config: commit_window must be at least 1")
	case cfg.WallBudget < MinWallBudget:
		return Config{}, fmt.Errorf("wave-shaper config: wall_budget must be at least %s", MinWallBudget)
	}
	return cfg, nil
}

func parsePositive(key, text string) (time.Duration, error) {
	d, err := time.ParseDuration(text)
	if err != nil {
		return 0, fmt.Errorf("wave-shaper config: %s: %w", key, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("wave-shaper config: %s must be positive", key)
	}
	return d, nil
}
