package core

func number(n *int64) int64 {
	if n == nil {
		return 0
	}
	return *n
}
