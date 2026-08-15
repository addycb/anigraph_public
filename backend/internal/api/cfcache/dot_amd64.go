package cfcache

import "golang.org/x/sys/cpu"

// dotAVX2 computes the dot product using AVX2 SIMD instructions.
// Implemented in dot_amd64.s.
func dotAVX2(a, b []float32) float32

// useAVX2 is set at init time based on CPUID.
var useAVX2 = cpu.X86.HasAVX2

func init() {
	if useAVX2 {
		dotImpl = dotAVX2
	}
}
