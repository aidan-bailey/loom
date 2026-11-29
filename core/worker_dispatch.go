package core

import (
	"errors"

	"github.com/aidan-bailey/loom/remote/wire"
)

// errWorkerNotBuilt is what the stubs refuse with until Tasks 7.3 and 7.5
// replace them.
var errWorkerNotBuilt = errors.New("remote worker requests are not built yet")

// WorkerConnected is a stub: Task 7.3 replaces it.
func (m *Model) WorkerConnected(worker string, conn uint64, hello wire.Hello, req ReqID) {
	m.refuse(req, 0, errWorkerNotBuilt)
}

// WorkerReport is a stub: Task 7.5 replaces it.
func (m *Model) WorkerReport(worker string, conn uint64, frame wire.Frame, req ReqID) {
	m.refuse(req, 0, errWorkerNotBuilt)
}

// WorkerDisconnected is a stub: Task 7.3 replaces it.
func (m *Model) WorkerDisconnected(worker string, conn uint64) {}
