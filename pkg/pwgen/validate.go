package pwgen

import (
	"strings"
)

// containsAllClasses validates that the password contains at least one
// character from each given character class. Can also contain other classes.
func containsAllClasses(pw string, classes ...string) bool {
CLASSES:
	for _, class := range classes {
		for _, ch := range class {
			if strings.Contains(pw, string(ch)) {
				continue CLASSES
			}
		}

		return false
	}

	return true
}

// containsMaxConsecutive validates that the password contains at most n
// identical consecutive characters.
func containsMaxConsecutive(pw string, n int) bool {
	var (
		last    rune
		hasLast bool
	)
	repCnt := 1

	for _, r := range pw {
		if hasLast && last == r {
			repCnt++
		} else {
			repCnt = 1
			hasLast = true
		}

		if repCnt > n {
			return false
		}

		last = r
	}

	return true
}
