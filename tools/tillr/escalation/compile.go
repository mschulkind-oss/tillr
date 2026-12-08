package escalation

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

var proseOnlyVerbs = []string{
	"inspect", "check", "review", "diagnose", "look",
	"read", "examine", "investigate", "verify", "see ",
}

// DecodeStrictTOML decodes raw TOML bytes into dst using DisallowUnknownFields(),
// rejecting unknown keys, duplicate keys, and malformed TOML with file-path errors.
func DecodeStrictTOML(path string, raw []byte, dst any) error {
	cleanPath := filepath.ToSlash(path)
	dec := toml.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%s: %w", cleanPath, err)
	}
	return nil
}

// ParseBytes decodes a single escalation TOML payload strictly.
func ParseBytes(path string, raw []byte) (Spec, error) {
	var sp Spec
	if err := DecodeStrictTOML(path, raw, &sp); err != nil {
		return Spec{}, err
	}
	return sp, nil
}

// ParseFile reads and strictly decodes one escalation/*.toml file.
func ParseFile(path string) (LoadedFile, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return LoadedFile{}, fmt.Errorf("%s: %w", filepath.ToSlash(path), err)
	}
	sp, err := ParseBytes(path, raw)
	if err != nil {
		return LoadedFile{}, err
	}
	return LoadedFile{
		File: filepath.ToSlash(path),
		Spec: sp,
	}, nil
}

// CompileDir reads all *.toml files in dir (sorted by filename), validates them,
// applies defaults, and runs static verification.
func CompileDir(dir string, opts ...Option) (*Compiled, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.ToSlash(dir), err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".toml") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)

	files := make([]LoadedFile, 0, len(names))
	for _, name := range names {
		lf, err := ParseFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		files = append(files, lf)
	}
	return CompileFiles(files, opts...)
}

// CompileFiles validates parsed escalation specs and applies defaults.
func CompileFiles(files []LoadedFile, opts ...Option) (*Compiled, error) {
	_ = buildVerifyConfig(opts)

	allRungs := map[string]bool{}
	declaredHoldIDs := map[string]bool{}
	seenHoldKeys := map[string]string{}

	type prefixHold struct {
		key    string
		rawID  string
		file   string
		prefix bool
	}
	var allHoldRefs []prefixHold

	compiledLadders := map[string]CompiledLadder{}
	compiledRetries := map[string]CompiledRetry{}
	var compiledHolds []CompiledHold

	// Pass 1: validate headers, ladders, and hold ID uniqueness / reservation / prefix collisions.
	for _, item := range files {
		file := item.File
		sp := item.Spec
		if sp.Schema != 1 {
			return nil, fmt.Errorf("%s: schema must be 1, got %d", file, sp.Schema)
		}
		if strings.TrimSpace(sp.Domain) == "" {
			return nil, fmt.Errorf("%s: domain must be non-empty", file)
		}

		ladderNames := make([]string, 0, len(sp.Ladder))
		for k := range sp.Ladder {
			ladderNames = append(ladderNames, k)
		}
		sort.Strings(ladderNames)

		for _, name := range ladderNames {
			lad := sp.Ladder[name]
			if len(lad.Rungs) == 0 {
				return nil, fmt.Errorf("%s: ladder.%s.rungs must be non-empty", file, name)
			}
			rungSet := map[string]bool{}
			for _, r := range lad.Rungs {
				if strings.TrimSpace(r) == "" {
					return nil, fmt.Errorf("%s: ladder.%s.rungs contains empty entry", file, name)
				}
				if rungSet[r] {
					return nil, fmt.Errorf("%s: ladder.%s.rungs has duplicate rung %q", file, name, r)
				}
				rungSet[r] = true
				allRungs[r] = true
			}
			if lad.Rungs[len(lad.Rungs)-1] != "owner" {
				return nil, fmt.Errorf("%s: ladder.%s.rungs must end in \"owner\", got %q", file, name, lad.Rungs[len(lad.Rungs)-1])
			}
			optRungs := make([]string, 0, len(lad.OptionalRungs))
			for _, opt := range lad.OptionalRungs {
				if !rungSet[opt] {
					return nil, fmt.Errorf("%s: ladder.%s.optional_rungs %q is not in rungs", file, name, opt)
				}
				optRungs = append(optRungs, opt)
			}
			directSet := map[string]bool{}
			for _, d := range lad.DirectToOwner {
				if strings.TrimSpace(d) == "" {
					return nil, fmt.Errorf("%s: ladder.%s.direct_to_owner contains empty entry", file, name)
				}
				directSet[d] = true
			}
			if !directSet["access"] || !directSet["owner"] {
				return nil, fmt.Errorf("%s: ladder.%s.direct_to_owner must include both \"access\" and \"owner\"", file, name)
			}

			ladderKey := name
			if item.Binding != "" {
				ladderKey = item.Binding + "." + name
			}
			compiledLadders[ladderKey] = CompiledLadder{
				Name:          ladderKey,
				Rungs:         append([]string{}, lad.Rungs...),
				OptionalRungs: optRungs,
				DirectToOwner: append([]string{}, lad.DirectToOwner...),
			}
		}

		for i, h := range sp.Holds {
			if strings.TrimSpace(h.ID) == "" {
				return nil, fmt.Errorf("%s: holds[%d].id must be non-empty", file, i)
			}
			if IsReservedCoreHoldID(h.ID) {
				return nil, fmt.Errorf("%s: hold %q redefines a reserved core hold ID", file, h.ID)
			}
			holdKey := h.ID
			if item.Binding != "" {
				holdKey = item.Binding + "." + h.ID
			}
			if prevFile, dup := seenHoldKeys[holdKey]; dup {
				return nil, fmt.Errorf("%s: duplicate hold id %q (already defined in %s)", file, holdKey, prevFile)
			}
			seenHoldKeys[holdKey] = file
			declaredHoldIDs[h.ID] = true
			declaredHoldIDs[holdKey] = true
			allHoldRefs = append(allHoldRefs, prefixHold{
				key:    holdKey,
				rawID:  h.ID,
				file:   file,
				prefix: h.MatchPrefix,
			})
		}
	}

	// Check overlapping match_prefix prefixes across holds.
	for i := 0; i < len(allHoldRefs); i++ {
		if !allHoldRefs[i].prefix {
			continue
		}
		a := allHoldRefs[i]
		for j := 0; j < len(allHoldRefs); j++ {
			if i == j {
				continue
			}
			b := allHoldRefs[j]
			if b.prefix {
				if strings.HasPrefix(a.rawID, b.rawID) || strings.HasPrefix(b.rawID, a.rawID) {
					return nil, fmt.Errorf("%s: hold %q match_prefix overlaps with %q in %s", a.file, a.rawID, b.rawID, b.file)
				}
			} else {
				if b.rawID == a.rawID || strings.HasPrefix(b.rawID, a.rawID+": ") || strings.HasPrefix(b.rawID, a.rawID+" ") {
					return nil, fmt.Errorf("%s: hold %q match_prefix overlaps with hold %q in %s", a.file, a.rawID, b.rawID, b.file)
				}
			}
		}
	}

	// Pass 2: validate retries (with defaults) and holds (with 7-kind bindings and targets).
	for _, item := range files {
		file := item.File
		sp := item.Spec

		retryNames := make([]string, 0, len(sp.Retry))
		for k := range sp.Retry {
			retryNames = append(retryNames, k)
		}
		sort.Strings(retryNames)

		for _, name := range retryNames {
			ret := sp.Retry[name]
			maxAttempts := DefaultMaxAttempts
			if ret.MaxAttempts != nil {
				maxAttempts = *ret.MaxAttempts
			}
			if maxAttempts < 1 {
				return nil, fmt.Errorf("%s: retry.%s.max_attempts must be >= 1, got %d", file, name, maxAttempts)
			}

			backoff := ret.Backoff
			if len(backoff) == 0 {
				backoff = append([]string{}, DefaultBackoff...)
			}
			backoffDurations := make([]time.Duration, 0, len(backoff))
			for _, b := range backoff {
				d, err := time.ParseDuration(b)
				if err != nil || d <= 0 {
					return nil, fmt.Errorf("%s: retry.%s.backoff %q must be a positive duration", file, name, b)
				}
				backoffDurations = append(backoffDurations, d)
			}

			onExhausted := strings.TrimSpace(ret.OnExhausted)
			if onExhausted == "" {
				onExhausted = DefaultOnExhausted
			}
			if err := validateTarget(onExhausted, allRungs, declaredHoldIDs, true); err != nil {
				return nil, fmt.Errorf("%s: retry.%s.on_exhausted %w", file, name, err)
			}

			retryKey := name
			if item.Binding != "" {
				retryKey = item.Binding + "." + name
			}
			compiledRetries[retryKey] = CompiledRetry{
				Name:             retryKey,
				MaxAttempts:      maxAttempts,
				Backoff:          append([]string{}, backoff...),
				BackoffDurations: backoffDurations,
				OnExhausted:      onExhausted,
			}
		}

		for _, h := range sp.Holds {
			if !IsValidClass(h.Class) {
				return nil, fmt.Errorf("%s: hold %q class %q is not in closed holdrules.Classes", file, h.ID, h.Class)
			}
			if strings.TrimSpace(h.Where) == "" {
				return nil, fmt.Errorf("%s: hold %q where must be non-empty", file, h.ID)
			}
			if strings.TrimSpace(h.Mover) == "" {
				return nil, fmt.Errorf("%s: hold %q mover must be non-empty", file, h.ID)
			}
			if strings.TrimSpace(h.HandlerKind) == "" {
				return nil, fmt.Errorf("%s: hold %q handler_kind must be non-empty", file, h.ID)
			}
			if !IsValidHandlerKind(h.HandlerKind) {
				return nil, fmt.Errorf("%s: hold %q handler_kind %q is not in closed 7-value HandlerKinds", file, h.ID, h.HandlerKind)
			}
			if strings.TrimSpace(h.HandlerID) == "" {
				return nil, fmt.Errorf("%s: hold %q handler_id must be non-empty (prose-only movers are forbidden)", file, h.ID)
			}

			kind := HandlerKind(h.HandlerKind)
			if err := validateStaticHandlerBinding(file, h.ID, kind, h.HandlerID, h.Mover, allRungs); err != nil {
				return nil, err
			}

			if strings.TrimSpace(h.SMState) == "" {
				return nil, fmt.Errorf("%s: hold %q sm_state must be non-empty", file, h.ID)
			}

			var timeoutDur time.Duration
			if h.Timeout != "" {
				d, err := time.ParseDuration(h.Timeout)
				if err != nil || d <= 0 {
					return nil, fmt.Errorf("%s: hold %q timeout %q must be a positive duration", file, h.ID, h.Timeout)
				}
				timeoutDur = d
				if strings.TrimSpace(h.OnTimeout) == "" {
					return nil, fmt.Errorf("%s: hold %q with timeout must declare on_timeout", file, h.ID)
				}
			}
			if strings.TrimSpace(h.OnTimeout) != "" {
				if err := validateTarget(h.OnTimeout, allRungs, declaredHoldIDs, false); err != nil {
					return nil, fmt.Errorf("%s: hold %q on_timeout %w", file, h.ID, err)
				}
			}

			holdKey := h.ID
			if item.Binding != "" {
				holdKey = item.Binding + "." + h.ID
			}
			compiledHolds = append(compiledHolds, CompiledHold{
				ID:              holdKey,
				RawID:           h.ID,
				Domain:          sp.Domain,
				Binding:         item.Binding,
				MatchPrefix:     h.MatchPrefix,
				Class:           h.Class,
				Where:           h.Where,
				Mover:           h.Mover,
				HandlerKind:     kind,
				HandlerID:       h.HandlerID,
				SMState:         h.SMState,
				Timeout:         h.Timeout,
				TimeoutDuration: timeoutDur,
				OnTimeout:       h.OnTimeout,
				Source:          file,
			})
		}
	}

	return &Compiled{
		Ladders: compiledLadders,
		Retries: compiledRetries,
		Holds:   compiledHolds,
	}, nil
}

func validateTarget(target string, allRungs, declaredHoldIDs map[string]bool, allowSoftFail bool) error {
	if allowSoftFail && target == "soft_fail" {
		return nil
	}
	if rungName, ok := strings.CutPrefix(target, "escalate:"); ok {
		if strings.TrimSpace(rungName) == "" {
			return fmt.Errorf("target %q has empty rung name", target)
		}
		if !allRungs[rungName] {
			return fmt.Errorf("references unknown rung %q", rungName)
		}
		return nil
	}
	if holdID, ok := strings.CutPrefix(target, "hold:"); ok {
		if strings.TrimSpace(holdID) == "" {
			return fmt.Errorf("target %q has empty hold id", target)
		}
		if !declaredHoldIDs[holdID] {
			return fmt.Errorf("references unknown hold %q", holdID)
		}
		return nil
	}
	return fmt.Errorf("invalid target %q (expected escalate:<rung>, hold:<hold_id>%s)", target, func() string {
		if allowSoftFail {
			return ", or soft_fail"
		}
		return ""
	}())
}

func validateStaticHandlerBinding(file, holdID string, kind HandlerKind, handlerID, mover string, allRungs map[string]bool) error {
	switch kind {
	case HandlerDrain:
		if !strings.HasPrefix(handlerID, "drain:") || len(handlerID) <= len("drain:") {
			return fmt.Errorf("%s: hold %q drain handler_id %q must have drain:<name> prefix", file, holdID, handlerID)
		}
		if action, ok := strings.CutPrefix(mover, "drain;"); ok {
			for _, clause := range strings.Split(action, " or ") {
				c := strings.ToLower(strings.TrimSpace(clause))
				for _, bad := range proseOnlyVerbs {
					if strings.HasPrefix(c, bad) {
						return fmt.Errorf("%s: hold %q mover %q is a prose-only inspection without an executable drain transition", file, holdID, mover)
					}
				}
			}
		}
	case HandlerWorker, HandlerDesigner:
		if !strings.HasPrefix(handlerID, "seat:") || len(handlerID) <= len("seat:") {
			return fmt.Errorf("%s: hold %q %s handler_id %q must have seat:<name> prefix", file, holdID, kind, handlerID)
		}
	case HandlerWhale:
		if handlerID != WhaleHandlerID {
			return fmt.Errorf("%s: hold %q whale handler_id %q must be %q", file, holdID, handlerID, WhaleHandlerID)
		}
		if len(allRungs) > 0 && !allRungs["whale"] {
			return fmt.Errorf("%s: hold %q uses handler_id %q which requires a \"whale\" rung in [ladder.*]", file, holdID, handlerID)
		}
	case HandlerOwner:
		if !IsOwnerHandlerID(handlerID) {
			return fmt.Errorf("%s: hold %q owner handler_id %q is outside OwnerHandlerIDs (%v)", file, holdID, handlerID, OwnerHandlerIDs)
		}
	case HandlerHook:
		if !strings.HasPrefix(handlerID, "hook:") || len(handlerID) <= len("hook:") {
			return fmt.Errorf("%s: hold %q hook handler_id %q must have hook:<name> prefix", file, holdID, handlerID)
		}
	case HandlerHistory:
		if handlerID != HandlerRetired {
			return fmt.Errorf("%s: hold %q history handler_id %q must be %q", file, holdID, handlerID, HandlerRetired)
		}
	}
	_ = slices.Contains(HandlerKinds, kind)
	return nil
}
