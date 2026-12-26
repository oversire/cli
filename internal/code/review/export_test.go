package review

// The rig of the tests of this package, for the tests of the routes in the package review_test.

type Rig = rig

const SendWait = sendWait

var (
	NewRig   = newRig
	BoundRig = boundRig
	CodeRig  = codeRig
	PROf     = prOf
)

// Restart makes an engine on the store and the fakes of r, as a daemon restart does.
func (r *rig) Restart(roots ...string) *Engine { return r.engine(roots...) }

// Frames gives the frames that the engine sent.
func (r *rig) Frames() []ReviewEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]ReviewEvent(nil), r.events...)
}
