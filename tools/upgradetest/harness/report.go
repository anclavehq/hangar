package harness

import (
	"fmt"
	"io"
	"sync"
)

const maxReportedErrors = 8

type Report struct {
	out io.Writer

	mu       sync.Mutex
	passed   int
	failed   int
	failures []string
}

func NewReport(out io.Writer) *Report {
	return &Report{out: out}
}

func (r *Report) Check(name string, errs ...error) bool {
	problems := nonNil(errs)

	r.mu.Lock()
	defer r.mu.Unlock()

	if len(problems) == 0 {
		r.passed++
		fmt.Fprintf(r.out, "PASS %s\n", name)
		return true
	}

	r.failed++
	r.failures = append(r.failures, name)
	fmt.Fprintf(r.out, "FAIL %s (%d problem(s))\n", name, len(problems))
	r.printProblems(problems)
	return false
}

func (r *Report) Note(name string, errs ...error) {
	problems := nonNil(errs)

	r.mu.Lock()
	defer r.mu.Unlock()

	if len(problems) == 0 {
		fmt.Fprintf(r.out, "OK   %s\n", name)
		return
	}

	fmt.Fprintf(r.out, "NOTE %s (%d difference(s), not counted)\n", name, len(problems))
	r.printProblems(problems)
}

func (r *Report) printProblems(problems []error) {
	for i, err := range problems {
		if i == maxReportedErrors {
			fmt.Fprintf(r.out, "     ... %d more\n", len(problems)-maxReportedErrors)
			return
		}
		fmt.Fprintf(r.out, "     - %v\n", err)
	}
}

func nonNil(errs []error) []error {
	var out []error
	for _, err := range errs {
		if err != nil {
			out = append(out, err)
		}
	}
	return out
}

func (r *Report) Info(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fmt.Fprintf(r.out, "INFO "+format+"\n", args...)
}

func (r *Report) Failed() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed
}

func (r *Report) Summary(tool string) string {
	r.mu.Lock()
	defer r.mu.Unlock()

	status := "PASS"
	if r.failed > 0 {
		status = "FAIL"
	}
	summary := fmt.Sprintf("%s %s: %d checks passed, %d failed", tool, status, r.passed, r.failed)
	for _, name := range r.failures {
		summary += "\n  failed: " + name
	}
	return summary
}
