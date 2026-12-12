package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// enumValue is a flag restricted to fixed values, checked at parse time so
// a bad value is a usage error.
type enumValue struct {
	value   string
	allowed []string
}

func newEnum(def string, allowed ...string) *enumValue {
	return &enumValue{value: def, allowed: allowed}
}

func (e *enumValue) String() string { return e.value }
func (e *enumValue) Type() string   { return "string" }

func (e *enumValue) Set(s string) error {
	if !slices.Contains(e.allowed, s) {
		return fmt.Errorf("invalid value '%s' [possible values: %s]", s, strings.Join(e.allowed, ", "))
	}
	e.value = s
	return nil
}

// enumListValue is a repeatable enumValue.
type enumListValue struct {
	values  []string
	allowed []string
}

func (e *enumListValue) String() string { return strings.Join(e.values, ",") }
func (e *enumListValue) Type() string   { return "stringArray" }

func (e *enumListValue) Set(s string) error {
	if !slices.Contains(e.allowed, s) {
		return fmt.Errorf("invalid value '%s' [possible values: %s]", s, strings.Join(e.allowed, ", "))
	}
	e.values = append(e.values, s)
	return nil
}

// conflicts rejects two flags given together; returned from PreRunE it is
// a usage error (exit 2).
func conflicts(cmd *cobra.Command, a, b string) error {
	if cmd.Flags().Changed(a) && cmd.Flags().Changed(b) {
		return fmt.Errorf("the argument '--%s' cannot be used with '--%s'", a, b)
	}
	return nil
}

func valueArgs(name string, allowed ...string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) != 1 {
			return fmt.Errorf("expected exactly one <%s>", strings.ToUpper(name))
		}
		if !slices.Contains(allowed, args[0]) {
			return fmt.Errorf("invalid value '%s' for '<%s>' [possible values: %s]", args[0], strings.ToUpper(name), strings.Join(allowed, ", "))
		}
		return nil
	}
}

func optValueArgs(name string, allowed ...string) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return nil
		}
		if len(args) > 1 {
			return fmt.Errorf("expected at most one [%s]", strings.ToUpper(name))
		}
		if !slices.Contains(allowed, args[0]) {
			return fmt.Errorf("invalid value '%s' for '[%s]' [possible values: %s]", args[0], strings.ToUpper(name), strings.Join(allowed, ", "))
		}
		return nil
	}
}
