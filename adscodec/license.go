// SPDX-License-Identifier: MIT

package adscodec

import "time"

// PortLicense is the AMS port of the licence server.
const PortLicense uint16 = 30

// Index groups of the licence server (AMS port [PortLicense]), from the source
// of AdsLib. ads-rs has the first two.
const (
	GroupLicenseSystem uint32 = 0x01010004 // Read, with the offsets below
	GroupLicenses      uint32 = 0x01010006 // Read: a [License] for each; 4 bytes give their number instead
	GroupLicenseName   uint32 = 0x0101000C // ReadWrite, data: the ID; answer: text
	GroupLicenseOrder  uint32 = 0x0101000D // ReadWrite, data: the ID; answer: text

	OffsetSystemID      uint32 = 1 // 16 bytes, a [GUID]
	OffsetPlatformID    uint32 = 2 // 2 bytes
	OffsetVolumeLicense uint32 = 5 // 4 bytes
	LicenseNameLen             = 64
	LicenseOrderLen            = 16
)

// LicenseStatus is whether a licence can be used. Other values are ADS error
// codes; see [ReturnCode].
type LicenseStatus uint32

// States of a licence that can be used.
const (
	LicenseValid   LicenseStatus = 0
	LicensePending LicenseStatus = 0x203
	LicenseTrial   LicenseStatus = 0x254
	LicenseOEM     LicenseStatus = 0x255
)

// Valid reports whether the licence can be used, also for a time only.
func (s LicenseStatus) Valid() bool {
	switch s {
	case LicenseValid, LicensePending, LicenseTrial, LicenseOEM:
		return true
	}
	return false
}

// LicenseLen is the length of an encoded [License].
const LicenseLen = 48

// License is a licence of a device.
type License struct {
	ID        GUID
	Expires   time.Time // the zero time when the device gives none
	Instances uint32    // 0 is one for the processor
	Used      uint32
	Status    LicenseStatus
	Volume    uint32
}

// ParseLicenses decodes the licences of a device.
func ParseLicenses(b []byte) ([]License, error) {
	if len(b)%LicenseLen != 0 {
		return nil, malformed("licences of %d bytes, want a multiple of %d", len(b), LicenseLen)
	}
	all := make([]License, 0, len(b)/LicenseLen)
	for ; len(b) > 0; b = b[LicenseLen:] {
		all = append(all, License{
			ID: GUID(b[:16]), Expires: timeOfFile(le.Uint64(b[16:])),
			Instances: le.Uint32(b[24:]), Used: le.Uint32(b[28:]),
			Status: LicenseStatus(le.Uint32(b[32:])), Volume: le.Uint32(b[36:]),
		})
	}
	return all, nil
}

// Append appends the encoded licence.
func (l License) Append(b []byte) []byte {
	b = append(b, l.ID[:]...)
	b = le.AppendUint64(b, fileTime(l.Expires))
	b = le.AppendUint32(le.AppendUint32(b, l.Instances), l.Used)
	b = le.AppendUint32(le.AppendUint32(b, uint32(l.Status)), l.Volume)
	return le.AppendUint64(b, 0) // not known; AdsLib ignores it
}
