package resilience

// holdBudgetLock makes the test another caller in a critical section of
// b: it takes b's lock and returns the function that ends the section the
// way the budget does.
func holdBudgetLock(b *RetryBudget) (release func()) {
	b.mu.Lock()
	return b.unlock
}
