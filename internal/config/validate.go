package config

import (
	"fmt"
	"regexp"
	"strings"

	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
)

// ValidationError names the offending field by its path in the drill file.
type ValidationError struct{ Field, Msg string }

func (e *ValidationError) Error() string { return e.Field + ": " + e.Msg }

func verr(field, format string, a ...any) error {
	return &ValidationError{Field: field, Msg: fmt.Sprintf(format, a...)}
}

var prefixRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,19}$`)

// Validate checks a (defaulted) drill and returns the first problem as *ValidationError.
func Validate(d *Drill) error {
	if d.APIVersion != APIVersion {
		return verr("apiVersion", "must be %q", APIVersion)
	}
	if d.Kind != Kind {
		return verr("kind", "must be %q", Kind)
	}
	if d.Metadata.Name == "" {
		return verr("metadata.name", "must not be empty")
	}
	if len(d.Metadata.Name) > 40 {
		return verr("metadata.name", "must be at most 40 characters")
	}
	if errs := validation.IsDNS1123Label(d.Metadata.Name); len(errs) > 0 {
		return verr("metadata.name", "must be a DNS-1123 label: %s", errs[0])
	}

	s := &d.Spec
	if len(s.Namespaces) == 0 {
		return verr("spec.namespaces", "must not be empty")
	}
	inNS := map[string]bool{}
	for i, ns := range s.Namespaces {
		f := fmt.Sprintf("spec.namespaces[%d]", i)
		if errs := validation.IsDNS1123Label(ns); len(errs) > 0 {
			return verr(f, "invalid namespace %q: %s", ns, errs[0])
		}
		if inNS[ns] {
			return verr(f, "duplicate namespace %q", ns)
		}
		inNS[ns] = true
	}

	b := s.Velero.Backup
	if (b.Name != "") == (b.LatestFrom != nil) {
		return verr("spec.velero.backup", "exactly one of name or latestFrom must be set")
	}
	if lf := b.LatestFrom; lf != nil {
		if (lf.Schedule != "") == (lf.IncludesNamespace != "") {
			return verr("spec.velero.backup.latestFrom", "exactly one of schedule or includesNamespace must be set")
		}
		if lf.IncludesNamespace != "" && !inNS[lf.IncludesNamespace] {
			return verr("spec.velero.backup.latestFrom.includesNamespace", "%q is not in spec.namespaces", lf.IncludesNamespace)
		}
	}

	if !prefixRE.MatchString(s.Sandbox.Prefix) || s.Sandbox.Prefix[len(s.Sandbox.Prefix)-1] != '-' {
		return verr("spec.sandbox.prefix", "must match ^[a-z0-9][a-z0-9-]{0,19}$ and end with '-'")
	}
	if np := s.Sandbox.NetworkPolicy; np != "deny-all" && np != "none" {
		return verr("spec.sandbox.networkPolicy", "must be deny-all or none")
	}

	for i, r := range s.Restore.ExcludedResources {
		if r == "" {
			return verr(fmt.Sprintf("spec.restore.excludedResources[%d]", i), "must not be empty")
		}
	}

	if s.Objectives.RTO.Duration <= 0 {
		return verr("spec.objectives.rto", "must be greater than 0")
	}
	if s.Objectives.RPO.Duration <= 0 {
		return verr("spec.objectives.rpo", "must be greater than 0")
	}

	if len(s.Checks) == 0 {
		return verr("spec.checks", "must not be empty")
	}
	names := map[string]bool{}
	hasData := false
	for i := range s.Checks {
		if err := validateCheck(i, &s.Checks[i], inNS, names); err != nil {
			return err
		}
		c := &s.Checks[i]
		hasData = hasData || c.Exec != nil || (c.HTTP != nil && c.HTTP.Expect.BodyRegex != "")
	}
	if !hasData {
		return verr("spec.checks", "at least one exec check or http check with bodyRegex (data check) is required")
	}
	return nil
}

func validateCheck(i int, c *Check, inNS, names map[string]bool) error {
	p := fmt.Sprintf("spec.checks[%d]", i)
	if c.Name == "" {
		return verr(p+".name", "must not be empty")
	}
	if names[c.Name] {
		return verr(p+".name", "duplicate check name %q", c.Name)
	}
	names[c.Name] = true

	n := 0
	for _, set := range []bool{c.PodsReady != nil, c.ResourceExists != nil, c.Exec != nil, c.HTTP != nil} {
		if set {
			n++
		}
	}
	if n != 1 {
		return verr(p, "exactly one of podsReady, resourceExists, exec or http must be set (got %d)", n)
	}

	switch {
	case c.PodsReady != nil:
		q := p + ".podsReady"
		if err := checkNS(q, c.PodsReady.Namespace, inNS); err != nil {
			return err
		}
		if err := checkSelector(q, c.PodsReady.Selector); err != nil {
			return err
		}
		if c.PodsReady.Min < 0 {
			return verr(q+".min", "must not be negative")
		}
	case c.ResourceExists != nil:
		q := p + ".resourceExists"
		r := c.ResourceExists
		if err := checkNS(q, r.Namespace, inNS); err != nil {
			return err
		}
		for _, f := range []struct{ n, v string }{{"apiVersion", r.APIVersion}, {"kind", r.Kind}, {"name", r.Name}} {
			if f.v == "" {
				return verr(q+"."+f.n, "must not be empty")
			}
		}
	case c.Exec != nil:
		q := p + ".exec"
		e := c.Exec
		if err := checkNS(q, e.Namespace, inNS); err != nil {
			return err
		}
		if err := checkSelector(q, e.Selector); err != nil {
			return err
		}
		if len(e.Command) == 0 {
			return verr(q+".command", "must not be empty")
		}
		if e.Expect.StdoutRegex != "" {
			if _, err := regexp.Compile(e.Expect.StdoutRegex); err != nil {
				return verr(q+".expect.stdoutRegex", "does not compile: %v", err)
			}
		}
	case c.HTTP != nil:
		q := p + ".http"
		h := c.HTTP
		if err := checkNS(q, h.Namespace, inNS); err != nil {
			return err
		}
		if err := checkSelector(q, h.Selector); err != nil {
			return err
		}
		if h.Port < 1 || h.Port > 65535 {
			return verr(q+".port", "must be between 1 and 65535")
		}
		if h.Scheme != "http" && h.Scheme != "https" {
			return verr(q+".scheme", "must be http or https")
		}
		if !strings.HasPrefix(h.Path, "/") {
			return verr(q+".path", "must start with /")
		}
		if strings.ContainsAny(h.Path, "?#") {
			return verr(q+".path", "query strings are not supported")
		}
		if h.Expect.BodyRegex != "" {
			if _, err := regexp.Compile(h.Expect.BodyRegex); err != nil {
				return verr(q+".expect.bodyRegex", "does not compile: %v", err)
			}
		}
	}
	return nil
}

func checkNS(prefix, ns string, inNS map[string]bool) error {
	if !inNS[ns] {
		return verr(prefix+".namespace", "%q is not in spec.namespaces", ns)
	}
	return nil
}

func checkSelector(prefix, sel string) error {
	if sel == "" {
		return verr(prefix+".selector", "must not be empty")
	}
	if _, err := labels.Parse(sel); err != nil {
		return verr(prefix+".selector", "invalid label selector: %v", err)
	}
	return nil
}
