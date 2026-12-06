// Package app runs the fxdrome and grabsong link handlers in one process, each on its own port.
//
//	MODULES=fxdrome,grabsong   which modules to run (default: both)
//	FXDROME_PORT=3000          GRABSONG_PORT=3001
//
//	navilinks                  start
//	navilinks --healthcheck    exit 0 if every enabled module answers /healthz
package app

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/quite-frasmotic/navilinks/internal/fxdrome"
	"github.com/quite-frasmotic/navilinks/internal/grabsong"
)

// module is one link handler.
type module interface {
	Name() string
	// Configure reads the environment and returns every configuration error.
	Configure(getenv func(string) string) []string
	Port() int
	// Start begins listening and serving in the background.
	Start() error
}

// Run configures and starts the modules selected by MODULES, then serves until ctx is done
// (SIGTERM), when modules can save their state. It returns the process exit code.
// With --healthcheck it only checks that every enabled module answers /healthz.
func Run(ctx context.Context, getenv func(string) string, args []string) int {
	log.SetFlags(0)
	log.SetOutput(os.Stdout)

	modules, errs := selectModules(getenv("MODULES"), []module{fxdrome.New(), grabsong.New()})
	for _, m := range modules {
		for _, e := range m.Configure(getenv) {
			errs = append(errs, m.Name()+": "+e)
		}
	}
	if err := checkPorts(modules); err != "" {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(os.Stderr, e)
		}
		return 1
	}

	if slices.Contains(args, "--healthcheck") {
		return healthcheck(modules)
	}

	for _, m := range modules {
		if err := m.Start(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}

	// The modules serve in the background. When ctx ends, let them save their state.
	<-ctx.Done()
	for _, m := range modules {
		if s, ok := m.(interface{ Stop() }); ok {
			s.Stop()
		}
	}
	return 0
}

// selectModules returns the modules named in the comma-separated list (all when empty).
func selectModules(list string, all []module) ([]module, []string) {
	if list == "" {
		return all, nil
	}
	var selected []module
	var unknown, names []string
	for _, m := range all {
		names = append(names, m.Name())
	}
	for _, name := range strings.Split(list, ",") {
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" {
			continue
		}
		i := slices.Index(names, name)
		if i < 0 {
			unknown = append(unknown, name)
			continue
		}
		selected = append(selected, all[i])
	}

	var errs []string
	if len(unknown) > 0 {
		errs = append(errs, fmt.Sprintf("MODULES: unknown module(s) %s; available: %s", strings.Join(unknown, ", "), strings.Join(names, ", ")))
	}
	if len(selected) == 0 && len(unknown) == 0 {
		errs = append(errs, "MODULES is empty")
	}
	return selected, errs
}

func checkPorts(modules []module) string {
	var ports []string
	seen := map[int]bool{}
	clash := false
	for _, m := range modules {
		ports = append(ports, fmt.Sprint(m.Port()))
		clash = clash || seen[m.Port()]
		seen[m.Port()] = true
	}
	if clash {
		return fmt.Sprintf("modules must use different ports (got %s)", strings.Join(ports, ", "))
	}
	return ""
}

// healthcheck returns 0 when every module answers /healthz with 200, else 1.
func healthcheck(modules []module) int {
	client := &http.Client{Timeout: 2500 * time.Millisecond}
	for _, m := range modules {
		res, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", m.Port()))
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", m.Name(), err)
			return 1
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			fmt.Fprintf(os.Stderr, "%s: HTTP %d\n", m.Name(), res.StatusCode)
			return 1
		}
	}
	return 0
}
