package sliceutil

// TakeFirst returns the first n elements of s.
func TakeFirst(s []int, n int) []int {
	if n > len(s) {
		n = len(s)
	}
	return s[:n]
}

// Contains reports whether v is in s.
func Contains(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
