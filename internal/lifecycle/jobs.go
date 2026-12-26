package lifecycle

import (
	"context"
	"sync/atomic"
)

// Jobs holds the process-wide owners for detached work started outside the scanner.
type Jobs struct {
	// Interruptible jobs are long or repeatable, so shutdown cancels them at once.
	Interruptible *Owner
	// Drained jobs are short and carry user intent, so shutdown lets them finish.
	Drained *Owner
}

// Why: free functions such as services.RecordTaskEdit start jobs and have no struct to inject an owner into.
var current atomic.Pointer[Jobs]

func init() {
	// Why: tests and CLI tools start jobs without installing owners; those must still run.
	Install(Jobs{Interruptible: New(context.Background()), Drained: New(context.Background())})
}

// Install replaces the process-wide owners and returns the previous ones.
func Install(jobs Jobs) Jobs {
	previous := current.Swap(&jobs)
	if previous == nil {
		return Jobs{}
	}
	return *previous
}

func Interruptible() *Owner { return current.Load().Interruptible }

func Drained() *Owner { return current.Load().Drained }
