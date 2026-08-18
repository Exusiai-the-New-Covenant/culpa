package diagnose

import (
	"strings"

	"github.com/KazdelPotatoLover/culpa/internal/runner"
)

type environmentMarker struct {
	kind   string
	values []string
}

var environmentMarkers = []environmentMarker{
	{kind: "network_bind", values: []string{
		"bind: operation not permitted",
		"bind: permission denied",
		"socket: operation not permitted",
	}},
	{kind: "address_in_use", values: []string{
		"address already in use",
		"EADDRINUSE",
	}},
	{kind: "permission_denied", values: []string{
		"operation not permitted",
		"permission denied",
		"EACCES",
		"EPERM",
	}},
	{kind: "dependency_missing", values: []string{
		"Cannot find module",
		"MODULE_NOT_FOUND",
		"ModuleNotFoundError",
		"ImportError: ",
		"command not found",
		"executable file not found",
		"No such file or directory",
		"cannot find package",
		"could not determine kind of name for C",
		"virtualenv",
	}},
	{kind: "service_unavailable", values: []string{
		"connection refused",
		"no route to host",
		"network is unreachable",
		"temporary failure in name resolution",
	}},
	{kind: "resource_exhausted", values: []string{
		"too many open files",
		"no space left on device",
		"cannot allocate memory",
		"resource temporarily unavailable",
	}},
}

func classifyEnvironment(res runner.Result, tree string, attempt int) *EnvironmentIssue {
	if res.StartErr != nil {
		kind := "command_unavailable"
		marker := res.StartErr.Error()
		lower := strings.ToLower(marker)
		if strings.Contains(lower, "permission denied") || strings.Contains(lower, "operation not permitted") {
			kind = "permission_denied"
		}
		return &EnvironmentIssue{Kind: kind, Tree: tree, Attempt: attempt, Marker: marker}
	}
	if res.TimedOut {
		return &EnvironmentIssue{Kind: "timeout", Tree: tree, Attempt: attempt}
	}

	output := res.Combined()
	lower := strings.ToLower(output)
	for _, group := range environmentMarkers {
		for _, marker := range group.values {
			if strings.Contains(lower, strings.ToLower(marker)) {
				return &EnvironmentIssue{Kind: group.kind, Tree: tree, Attempt: attempt, Marker: marker}
			}
		}
	}
	return nil
}

func sameEnvironment(a, b *EnvironmentIssue) bool {
	return a != nil && b != nil && a.Kind == b.Kind && blocksCleanTree(a)
}

func blocksCleanTree(issue *EnvironmentIssue) bool {
	if issue == nil {
		return false
	}
	switch issue.Kind {
	case "network_bind", "address_in_use", "service_unavailable", "resource_exhausted":
		return true
	default:
		return false
	}
}

func environmentHint(issue *EnvironmentIssue) string {
	if issue == nil {
		return "inspect the retained stdout/stderr logs and verify the test environment"
	}
	switch issue.Kind {
	case "network_bind":
		return "run in an environment that permits local socket binding, or target a test that does not require it"
	case "address_in_use":
		return "free the required port or configure the test to use an available port"
	case "permission_denied":
		return "check sandbox, filesystem, and process permissions"
	case "dependency_missing":
		return "install the missing dependency or pass --link for gitignored project dependencies"
	case "service_unavailable":
		return "start the required service and verify its network address"
	case "resource_exhausted":
		return "free the exhausted resource or narrow the test command"
	case "timeout":
		return "raise --timeout, or narrow the command to the failing test"
	case "git_baseline":
		return "make the Git metadata and system temporary directory writable"
	default:
		return "check the command name and the test environment"
	}
}
