//go:build !linux

package labguest

import "io"

// servePTY: the guest agent only runs on Linux.
func servePTY(conn io.Writer, _ io.Reader, _ Request) {
	writeJSON(conn, PTYReply{Error: "terminals need Linux"})
}
