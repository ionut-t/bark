package redact

import (
	"fmt"
	"strings"

	"github.com/ionut-t/bark/v2/internal/findings"
)

// Findings returns a critical finding for each secret diff adds (see
// Added). Bark makes them itself, without the model, which only sees the
// secrets masked and is told not to report the placeholders.
func Findings(diff string) []findings.Event {
	var events []findings.Event
	secrets, ids := addedIDs(diff)
	for _, s := range secrets {
		events = append(events, findings.Event{Finding: &findings.Finding{
			File:     s.File,
			Line:     s.Line,
			Severity: findings.Critical,
			Category: "security",
			Title:    fmt.Sprintf("Hard-coded secret (%s)", s.Kind),
			Body: fmt.Sprintf("This line adds what looks like a secret (%s). Bark keeps it from the model, "+
				"but anyone who can read this change can read it. If it has been pushed, treat it as leaked: revoke or rotate it, "+
				"then load it from the environment or a secret store instead of the code.", s.Kind),
			SecretIDs: ids[s],
		}})
	}
	return events
}

// FindingsInFile returns the findings Findings makes when a diff adds path
// with content whole. Reading the file as a diff gives each secret the ID it
// has in one.
func FindingsInFile(path, content string) []findings.Event {
	lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	return Findings(fmt.Sprintf("+++ b/%s\n@@ -0,0 +1,%d @@\n+%s\n", path, len(lines), strings.Join(lines, "\n+")))
}
