package e2e_test

// Three defects an independent review found on 5 December, from acceptance/test_fixes.py (Integrity), ported
// 11 December 2026.

func stepNamed(result map[string]any, name string) map[string]any {
	for _, s := range result["steps"].([]any) {
		if step := s.(map[string]any); step["name"] == name {
			return step
		}
	}
	return nil
}
