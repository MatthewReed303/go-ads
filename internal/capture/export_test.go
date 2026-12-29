// SPDX-License-Identifier: MIT

package capture

// SetMaxMessages changes how many messages are kept, and returns what puts it back.
func SetMaxMessages(n int) (back func()) {
	old := maxMessages
	maxMessages = n
	return func() { maxMessages = old }
}

// MaxReference is how many bytes the results of a decoder have at most.
const MaxReference = maxReference
