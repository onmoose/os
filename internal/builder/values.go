package builder

// The values a build is given (#688, APP_HOSTING.md # Import a project #
// Settings): build arguments and BuildKit secrets. No value is in the
// arguments of any process outside the builder: each one goes in the Docker
// CLI's own environment, and the script in the builder container puts it where
// buildctl wants it.

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Value is one value for a build.
type Value struct {
	Name  string
	Value string
	// Arg makes it a build argument, Secret a BuildKit secret with the id
	// Name. A value can be both.
	Arg    bool
	Secret bool
}

// valuePrefix keeps a value's name apart from the builder's own variables, so a
// setting called PATH or BUILDKITD_FLAGS cannot change the builder.
const valuePrefix = "MOOSE_V_"

var valueName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// startScript adds each value to buildctl's arguments, inside the builder. The
// names are checked (valueName) and no value is read as shell. The `echo .`
// keeps the line breaks at the end of a value.
//
// The Docker socket proxy closes a stream that is quiet for 10 minutes, and a
// long step can be. The empty lines are not kept in the log.
const startScript = `while sleep 60; do echo >&2; done &
for n in $MOOSE_BUILD_ARGS; do v="$(printenv "MOOSE_V_$n"; echo .)"; v="${v%??}"; set -- "$@" --opt "build-arg:$n=$v"; done
for n in $MOOSE_BUILD_SECRETS; do set -- "$@" --secret "id=$n,env=MOOSE_V_$n"; done
unset v
exec buildctl-daemonless.sh "$@"`

// valueFlags is what docker run needs for the values: flags that name the
// variables, and the environment of the CLI that holds them.
func valueFlags(values []Value) (flags, env []string, err error) {
	var args, secrets []string
	for _, v := range values {
		if !valueName.MatchString(v.Name) || strings.ContainsRune(v.Value, 0) {
			return nil, nil, fmt.Errorf("a build value has a name or a byte that cannot be passed on")
		}
		flags, env = append(flags, "-e", valuePrefix+v.Name), append(env, valuePrefix+v.Name+"="+v.Value)
		if v.Arg {
			args = append(args, v.Name)
		}
		if v.Secret {
			secrets = append(secrets, v.Name)
		}
	}
	if len(args) > 0 {
		flags = append(flags, "-e", "MOOSE_BUILD_ARGS="+strings.Join(args, " "))
	}
	if len(secrets) > 0 {
		flags = append(flags, "-e", "MOOSE_BUILD_SECRETS="+strings.Join(secrets, " "))
	}
	return flags, env, nil
}

// minHidden is the shortest value Hide replaces. A shorter one would blank
// ordinary words of a log.
const minHidden = 6

// Hide returns what puts *** where a log line holds one of the values, or one
// line of a value that has several. nil hides nothing.
func Hide(values []string) *strings.Replacer {
	var parts []string
	for _, v := range values {
		for _, line := range strings.Split(v, "\n") {
			if line = strings.TrimRight(line, "\r"); len(line) >= minHidden {
				parts = append(parts, line)
			}
		}
	}
	if len(parts) == 0 {
		return nil
	}
	// The longest first: a value can hold another one.
	slices.SortFunc(parts, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	pairs := make([]string, 0, 2*len(parts))
	for _, p := range parts {
		pairs = append(pairs, p, "***")
	}
	return strings.NewReplacer(pairs...)
}
