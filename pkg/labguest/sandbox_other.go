//go:build !linux

package labguest

// initCopy: the guest agent only runs on Linux.
func initCopy(Request) Reply {
	return Reply{Code: "failed", Error: "init needs Linux"}
}
