package ssh

import (
	"context"
	"errors"
	"strconv"

	"github.com/orvice/FishOps/internal/store"
)

// ExecAuditMetadata describes an attempted synchronous execution for its audit
// row. The status words match those of asynchronous jobs. It takes no output and
// drops the error text, which may quote the remote host.
func ExecAuditMetadata(exitCode int, err error) map[string]string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return map[string]string{store.AuditMetaSSHStatus: "timed_out"}
	case err != nil:
		return map[string]string{store.AuditMetaSSHStatus: "failed"}
	}
	status := "succeeded"
	if exitCode != 0 {
		status = "failed"
	}
	return map[string]string{
		store.AuditMetaSSHStatus:   status,
		store.AuditMetaSSHExitCode: strconv.Itoa(exitCode),
	}
}
