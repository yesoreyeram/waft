package config

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Env maps environment variable names to the configuration fields they
// override. The mapping is written by hand, so it also documents every
// variable a program reads:
//
//	env := config.Env{
//		"WAFT_HTTP_ADDR":    &cfg.HTTP.Addr,     // *string
//		"WAFT_HTTP_PORT":    &cfg.HTTP.Port,     // *int
//		"WAFT_DEBUG":        &cfg.Debug,         // *bool
//		"WAFT_HTTP_TIMEOUT": &cfg.HTTP.Timeout,  // *time.Duration
//		"WAFT_ORIGINS":      &cfg.HTTP.Origins,  // *[]string, comma-separated
//		"WAFT_DB_PASSWORD":  &cfg.DB.Password,   // *SecretRef
//		"WAFT_DB_USER":      &cfg.DB.User,       // *Sensitive
//	}
//
// Supported targets are *string, *int, *bool, *[time.Duration], *[]string,
// *[SecretRef] and *[Sensitive]. Values are parsed with [strconv.Atoi],
// [strconv.ParseBool] and [time.ParseDuration]; lists are split on commas,
// with spaces around items trimmed and empty items dropped.
type Env map[string]any

// Apply overrides each mapped field whose variable is set, as reported by
// lookup (usually [os.LookupEnv]). A variable that is set to the empty
// string still overrides a string or list field; for other types it is an
// error. Apply reports every problem at once, as [*Errors] keyed by the
// variable name, and never includes variable values in errors. Fields of
// variables with invalid values are left unchanged.
func (e Env) Apply(lookup func(name string) (string, bool)) error {
	var errs Errors
	names := make([]string, 0, len(e))
	for name := range e {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if err := checkTarget(e[name]); err != nil {
			errs.Add(name, err.Error())
			continue
		}
		value, ok := lookup(name)
		if !ok {
			continue
		}
		if err := set(e[name], value); err != nil {
			errs.Add(name, err.Error())
		}
	}
	return errs.Err()
}

// set parses value into target, which checkTarget accepted. Errors never
// include value.
func set(target any, value string) error {
	switch p := target.(type) {
	case *string:
		*p = value
	case *Sensitive:
		*p = NewSensitive(value)
	case *[]string:
		*p = splitList(value)
	case *int:
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			return errors.New("must be an integer")
		}
		*p = n
	case *bool:
		b, err := strconv.ParseBool(strings.TrimSpace(value))
		if err != nil {
			return errors.New("must be true or false")
		}
		*p = b
	case *time.Duration:
		d, err := time.ParseDuration(strings.TrimSpace(value))
		if err != nil {
			return errors.New("must be a duration such as 30s or 5m")
		}
		*p = d
	case *SecretRef:
		ref, err := ParseSecretRef(value)
		if err != nil {
			return err
		}
		*p = ref
	}
	return nil
}

// splitList splits a comma-separated list, trimming spaces and dropping
// empty items. An empty value gives an empty, non-nil list.
func splitList(value string) []string {
	out := []string{}
	for item := range strings.SplitSeq(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// checkTarget reports an unsupported or nil target, so that a mistake in
// the mapping fails at start-up even when the variable is not set.
func checkTarget(target any) error {
	var isNil bool
	switch p := target.(type) {
	case *string:
		isNil = p == nil
	case *Sensitive:
		isNil = p == nil
	case *[]string:
		isNil = p == nil
	case *int:
		isNil = p == nil
	case *bool:
		isNil = p == nil
	case *time.Duration:
		isNil = p == nil
	case *SecretRef:
		isNil = p == nil
	default:
		return fmt.Errorf("unsupported target type %T", target)
	}
	if isNil {
		return errors.New("target is a nil pointer")
	}
	return nil
}
