package buildstate

import (
	"strings"
	"time"
)

// Note appends one line to the project's build.log from the host (not from a dev loop), for an event the builds do not
// show by themselves, such as a reset of the preview data: `=== <text> (2026-12-06T10:00:00Z) ===`. The text is cut to
// one line. It goes through os.Root like every other write here. Best effort: a failure is not reported.
func Note(dir, text string) {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" {
		return
	}
	if len(text) > 300 {
		text = text[:300]
	}
	_ = writeFile(dir, Dir+"/"+LogFile, []byte("=== "+text+" ("+stamp(time.Now())+") ===\n"), true)
}
