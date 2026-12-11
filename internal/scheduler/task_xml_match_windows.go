//go:build windows

package scheduler

import (
	"errors"
	"os/user"
	"strings"
)

// WindowsTaskSpecMatchesXML compares an observed task definition with the
// existing Windows task writer's output for the current user. It does not read
// or mutate the scheduler, or establish ownership of an existing registration.
// The writer leaves the scheduling engine unspecified; native true/false
// materialization is accepted without changing any task settings.
// Callers must observe runtime state separately before reporting it enabled.
func WindowsTaskSpecMatchesXML(observed []byte, spec TaskSpec) (bool, error) {
	current, err := user.Current()
	if err != nil {
		return false, err
	}
	ownerSID := strings.TrimSpace(current.Uid)
	if ownerSID == "" {
		return false, errors.New("task definition current user SID is empty")
	}
	// The legacy migration owner returns a short account name. This read-only
	// comparison uses the complete current identity and never resolves an alias
	// supplied by the observed XML.
	return taskDefinitionsEquivalent(observed, []byte(buildCreateXML(spec, ownerSID)), taskDefinitionMatchContext{
		currentSID: ownerSID, currentAccount: current.Username,
	})
}
