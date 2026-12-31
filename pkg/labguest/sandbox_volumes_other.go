//go:build !linux

package labguest

// The guest agent only runs on Linux.

func mountVolumes([]VolumeMount) Reply {
	return Reply{Code: "failed", Error: "volumes need Linux"}
}

func unmountVolumes([]VolumeMount) Reply {
	return Reply{Code: "failed", Error: "volumes need Linux"}
}
