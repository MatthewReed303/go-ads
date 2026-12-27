// SPDX-License-Identifier: MIT

package adscodec

// SumHandle is the result of one item of a sum that adds notifications.
type SumHandle struct {
	Code   ReturnCode
	Handle uint32 // of the notification; 0 when the item failed
}

// Err returns the code as an error, or nil for [CodeOK].
func (r SumHandle) Err() error { return SumResult{Code: r.Code}.Err() }

// AppendSumAddNotificationRequest appends the data of a sum that adds
// notifications to b: the data of an AddDeviceNotification request for each item.
func AppendSumAddNotificationRequest(b []byte, items []AddNotificationRequest) ([]byte, error) {
	for _, r := range items {
		var err error
		if b, err = r.Append(b); err != nil {
			return nil, err
		}
	}
	return b, nil
}

// ParseSumAddNotificationRequest decodes the data of a sum that adds n
// notifications.
func ParseSumAddNotificationRequest(b []byte, n uint32) ([]AddNotificationRequest, error) {
	if n == 0 || uint64(len(b)) != uint64(n)*AddNotificationLen {
		return nil, malformed("sum of %d notifications to add in %d bytes", n, len(b))
	}
	items := make([]AddNotificationRequest, n)
	for i := range items {
		items[i] = parseAddNotification(b[i*AddNotificationLen:])
	}
	return items, nil
}

// AppendSumHandles appends the answer to a sum that adds notifications to b.
func AppendSumHandles(b []byte, results []SumHandle) []byte {
	for _, r := range results {
		b = le.AppendUint32(b, uint32(r.Code))
		b = le.AppendUint32(b, r.Handle)
	}
	return b
}

// ParseSumHandles decodes the answer to a sum that adds n notifications: a code
// and a handle for each, one item after the other. The handle of an item that
// failed is 0, whatever the device sent.
func ParseSumHandles(b []byte, n int) ([]SumHandle, error) {
	if n < 0 || len(b)%8 != 0 || len(b)/8 != n {
		return nil, malformed("answer of %d bytes for %d notifications to add", len(b), n)
	}
	results := make([]SumHandle, n)
	for i := range results {
		if results[i].Code = ReturnCode(le.Uint32(b[i*8:])); results[i].Code == CodeOK {
			results[i].Handle = le.Uint32(b[i*8+4:])
		}
	}
	return results, nil
}

// AppendSumDeleteNotificationRequest appends the data of a sum that deletes
// notifications to b. The answer has a code for each: see [ParseSumWriteAnswer].
func AppendSumDeleteNotificationRequest(b []byte, handles []uint32) []byte {
	for _, h := range handles {
		b = le.AppendUint32(b, h)
	}
	return b
}

// ParseSumDeleteNotificationRequest decodes the data of a sum that deletes n
// notifications.
func ParseSumDeleteNotificationRequest(b []byte, n uint32) ([]uint32, error) {
	if n == 0 || uint64(len(b)) != uint64(n)*4 {
		return nil, malformed("sum of %d notifications to delete in %d bytes", n, len(b))
	}
	handles := make([]uint32, n)
	for i := range handles {
		handles[i] = le.Uint32(b[i*4:])
	}
	return handles, nil
}
