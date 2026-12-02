package main

import (
	"fmt"
	"math"
)

// Add returns the sum of two int64 values with overflow detection.
func Add(a, b int64) (int64, error) {
	sum := a + b
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, fmt.Errorf("integer overflow")
	}
	return sum, nil
}

func main() {
	result, err := Add(42, 58)
	if err != nil {
		fmt.Println("Error:", err)
		return
	}
	fmt.Printf("42 + 58 = %d\n", result)
}
