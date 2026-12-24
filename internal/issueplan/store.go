package issueplan

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/vnovick/itervox/internal/atomicfs"
)

// DirName is the plans directory under a project's .itervox/.
const DirName = "plans"

// maxPlanFileBytes bounds what Load reads: a plan, its conversation
// included (MaxRounds rounds of bounded text), is cut far below this.
const maxPlanFileBytes = 4 << 20

// Store keeps one JSON file per issue under its directory
// (.itervox/plans/<identifier>.json). Safe for concurrent use within the
// process; every read-modify-write goes through Update.
type Store struct {
	dir string
	mu  sync.Mutex
}

// NewStore returns the store of the plans under dir.
func NewStore(dir string) *Store { return &Store{dir: dir} }

// Dir is the store's directory.
func (s *Store) Dir() string { return s.dir }

func (s *Store) path(identifier string) (string, error) {
	if !ValidIdentifier(identifier) {
		return "", ErrInvalidIdentifier
	}
	return filepath.Join(s.dir, identifier+".json"), nil
}

// Load returns identifier's plan; false when it has none.
func (s *Store) Load(identifier string) (Plan, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load(identifier)
}

func (s *Store) load(identifier string) (Plan, bool, error) {
	p, err := s.path(identifier)
	if err != nil {
		return Plan{}, false, err
	}
	f, err := os.Open(p)
	if errors.Is(err, os.ErrNotExist) {
		return Plan{}, false, nil
	}
	if err != nil {
		return Plan{}, false, fmt.Errorf("issueplan: open plan: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxPlanFileBytes+1))
	if err != nil {
		return Plan{}, false, fmt.Errorf("issueplan: read plan: %w", err)
	}
	if len(data) > maxPlanFileBytes {
		return Plan{}, false, fmt.Errorf("issueplan: plan file %s is larger than %d bytes", filepath.Base(p), maxPlanFileBytes)
	}
	var plan Plan
	if err := json.Unmarshal(data, &plan); err != nil {
		return Plan{}, false, fmt.Errorf("issueplan: parse plan %s: %w", filepath.Base(p), err)
	}
	if plan.Identifier != identifier {
		return Plan{}, false, fmt.Errorf("issueplan: plan file %s names another issue", filepath.Base(p))
	}
	return plan, true, nil
}

func (s *Store) save(plan Plan) error {
	p, err := s.path(plan.Identifier)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("issueplan: create plans dir: %w", err)
	}
	plan.Version = Version
	data, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return fmt.Errorf("issueplan: encode plan: %w", err)
	}
	if err := atomicfs.WriteFile(p, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("issueplan: write plan: %w", err)
	}
	return nil
}

// Update loads identifier's plan, lets fn change it (exists reports
// whether there was one) and saves the result, all under the store's lock.
// An fn error saves nothing and is returned.
func (s *Store) Update(identifier string, fn func(p *Plan, exists bool) error) (Plan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	plan, ok, err := s.load(identifier)
	if err != nil {
		return Plan{}, err
	}
	if !ok {
		plan = Plan{Identifier: identifier}
	}
	if err := fn(&plan, ok); err != nil {
		return Plan{}, err
	}
	plan.Identifier, plan.Version = identifier, Version
	if err := s.save(plan); err != nil {
		return Plan{}, err
	}
	return plan, nil
}

// Delete removes identifier's plan; no plan is not an error.
func (s *Store) Delete(identifier string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.path(identifier)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("issueplan: delete plan: %w", err)
	}
	return nil
}

// List returns every readable plan in the store, in no set order, with
// the files it could not read. A missing directory is no plans.
func (s *Store) List() ([]Plan, []error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, []error{fmt.Errorf("issueplan: list plans: %w", err)}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var plans []Plan
	var errs []error
	for _, e := range entries {
		name := e.Name()
		id, ok := strings.CutSuffix(name, ".json")
		if !ok || e.IsDir() || !ValidIdentifier(id) {
			continue
		}
		p, found, err := s.load(id)
		switch {
		case err != nil:
			errs = append(errs, err)
		case found:
			plans = append(plans, p)
		}
	}
	return plans, errs
}

// ApprovedIdentifiers are the issues a plan approves for the plan gate:
// the issue itself once its plan is approved or split, and the sub-issues
// a split created. None for any other status.
func ApprovedIdentifiers(p Plan) []string {
	switch p.Status {
	case StatusApproved:
		return []string{p.Identifier}
	case StatusSplit:
		ids := []string{p.Identifier}
		for _, c := range p.Children {
			if c.Identifier != "" {
				ids = append(ids, c.Identifier)
			}
		}
		return ids
	}
	return nil
}
