package cfcache

var dotImpl = dotUnrolled

func dotSIMD(a, b []float32) float32 {
	return dotImpl(a, b)
}
