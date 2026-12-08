package transfer

import "time"

// Hooks for the external tests, which play one side of a session by hand.
var (
	NegotiateSenderForTest   = negotiateSender
	NegotiateReceiverForTest = negotiateReceiver
	WriteSignalMsgForTest    = writeSignalMsg
	ReadSignalMsgForTest     = readSignalMsg
)

// SetPeerLeftGraceForTest shortens the wait after the relay reported that the
// other side left, and returns a function that restores it.
func SetPeerLeftGraceForTest(d time.Duration) (restore func()) {
	old := peerLeftGrace
	peerLeftGrace = d
	return func() { peerLeftGrace = old }
}

// SetDrainIdleForTest shortens the end-of-transfer wait for the send buffer,
// and returns a function that restores it.
func SetDrainIdleForTest(d time.Duration) (restore func()) {
	old := drainIdle
	drainIdle = d
	return func() { drainIdle = old }
}
