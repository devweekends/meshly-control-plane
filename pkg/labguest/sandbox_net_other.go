//go:build !linux

package labguest

// setNet: the guest agent only runs on Linux.
func setNet(*NetConfig) Reply {
	return Reply{Code: "failed", Error: "net needs Linux"}
}
