package proxy

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/q15co/q15/libs/proxy-contract/approval"
	"golang.org/x/net/publicsuffix"
)

const maxTokenRules = 128

type boundFlow struct {
	Flow    approval.TokenFlow `json:"flow"`
	Binding string             `json:"binding"`
}

type savedRule struct {
	boundFlow
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
}

type tokenRules struct {
	mu     sync.Mutex
	file   string
	saved  []savedRule
	missed []savedRule
}

func relatedOrigins(source, target destination) bool {
	if source == target {
		return true
	}
	if source.port != target.port {
		return false
	}
	if _, err := netip.ParseAddr(source.host); err == nil {
		return false
	}
	if _, err := netip.ParseAddr(target.host); err == nil {
		return false
	}
	a, errA := publicsuffix.EffectiveTLDPlusOne(source.host)
	b, errB := publicsuffix.EffectiveTLDPlusOne(target.host)
	return errA == nil && errB == nil && a == b
}

var (
	hashSegment = regexp.MustCompile(`^[a-fA-F0-9]{16,128}$`)
	uuidSegment = regexp.MustCompile(`(?i)^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
)

// Only the final segment may vary. Clients choose between server-computed
// scopes by ID and cannot supply hosts, expressions or partial paths.
func patternPath(path string) string {
	slash := strings.LastIndexByte(path, '/') + 1
	last := path[slash:]
	switch {
	case hashSegment.MatchString(last):
		return path[:slash] + "{hex:" + strconv.Itoa(len(last)) + "}"
	case uuidSegment.MatchString(last):
		return path[:slash] + "{uuid}"
	}
	return path
}

func (f boundFlow) pattern() boundFlow {
	f.Flow.Source.Path = patternPath(f.Flow.Source.Path)
	f.Flow.Destination.Path = patternPath(f.Flow.Destination.Path)
	return f
}

func (r savedRule) preview(suggest bool) approval.TokenRule {
	result := approval.TokenRule{ID: r.ID, Flow: r.Flow, CreatedAt: r.CreatedAt}
	if suggest {
		if pattern := r.pattern(); pattern != r.boundFlow {
			result.Pattern = &pattern.Flow
		}
	}
	return result
}

func (r *tokenRules) load(stateDir string) error {
	r.file = filepath.Join(strings.TrimSpace(stateDir), "credential-rules.json")
	data, err := os.ReadFile(r.file)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if !json.Valid(data) || dec.Decode(&r.saved) != nil || len(r.saved) > maxTokenRules {
		return errors.New("invalid credential rule store")
	}
	seen := make(map[string]bool)
	for _, rule := range r.saved {
		binding, err := hex.DecodeString(rule.Binding)
		src, dst := rule.Flow.Source, rule.Flow.Destination
		a, errA := parseDestination(src.Host, 443)
		b, errB := parseDestination(dst.Host, 443)
		if err != nil || len(binding) != 32 || rule.ID == "" || seen[rule.ID] ||
			rule.CreatedAt.IsZero() ||
			errA != nil ||
			errB != nil ||
			!relatedOrigins(a, b) ||
			src.Field == "" ||
			src.Path == "" ||
			dst.Path == "" {
			return errors.New("invalid saved credential rule")
		}
		seen[rule.ID] = true
	}
	return nil
}

// Publish the new in-memory snapshot only after its private file has been
// replaced. A write failure must never silently grant an approval.
func (r *tokenRules) persist(next []savedRule) error {
	if r.file == "" || len(next) > maxTokenRules {
		return errors.New("credential rule store unavailable or full")
	}
	file, err := os.CreateTemp(filepath.Dir(r.file), ".credential-rules-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = json.NewEncoder(file).Encode(next)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(file.Name(), r.file); err != nil {
		return err
	}
	r.saved = next
	return nil
}

func (r *tokenRules) permits(flow boundFlow) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.matches(flow)
}

func (r *tokenRules) matches(flow boundFlow) bool {
	pattern := flow.pattern()
	for _, rule := range r.saved {
		if rule.boundFlow == flow || rule.boundFlow == pattern {
			return true
		}
	}
	return false
}

func (r *tokenRules) missedApproval(flow boundFlow) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.matches(flow) {
		return
	}
	r.missed = slices.DeleteFunc(r.missed, func(s savedRule) bool { return s.boundFlow == flow })
	r.missed = append(
		[]savedRule{{boundFlow: flow, ID: rand.Text(), CreatedAt: time.Now().UTC()}},
		r.missed...)
	r.missed = r.missed[:min(maxTokenRules, len(r.missed))]
}

func (r *tokenRules) remember(flow boundFlow, pattern bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.save(flow, pattern)
}

func (r *tokenRules) save(flow boundFlow, pattern bool) error {
	if pattern {
		if flow == flow.pattern() {
			return errors.New("no suggested pattern")
		}
		flow = flow.pattern()
	}
	if r.matches(flow) {
		return nil
	}
	rule := savedRule{boundFlow: flow, ID: rand.Text(), CreatedAt: time.Now().UTC()}
	return r.persist(append([]savedRule{rule}, r.saved...))
}

func (r *tokenRules) manage(req approval.EgressRequest) approval.EgressResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	r.missed = slices.DeleteFunc(r.missed, func(s savedRule) bool {
		return !now.Before(s.CreatedAt.Add(24*time.Hour)) || r.matches(s.boundFlow)
	})
	byID := func(s savedRule) bool { return s.ID == req.ID }
	result := approval.EgressResult{Status: "rules"}
	switch req.Action {
	case "revoke_rule":
		index := slices.IndexFunc(r.saved, byID)
		if index < 0 {
			result.Status = "expired"
		} else if r.persist(slices.Delete(slices.Clone(r.saved), index, index+1)) != nil {
			result.Status = "rule_error"
		}
	case "save_rule", "save_pattern", "dismiss_rule":
		index := slices.IndexFunc(r.missed, byID)
		if index < 0 {
			result.Status = "expired"
		} else if req.Action != "dismiss_rule" && r.save(r.missed[index].boundFlow, req.Action == "save_pattern") != nil {
			result.Status = "rule_error"
		} else {
			r.missed = slices.Delete(r.missed, index, index+1)
		}
	}
	for _, rule := range r.saved {
		result.Rules = append(result.Rules, rule.preview(false))
	}
	for _, rule := range r.missed {
		p := rule.preview(true)
		expires := rule.CreatedAt.Add(24 * time.Hour)
		p.ExpiresAt = &expires
		result.Suggestions = append(result.Suggestions, p)
	}
	return result
}
