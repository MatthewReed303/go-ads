// SPDX-License-Identifier: MIT

package client

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// SystemService is the system service of a TwinCAT device, on AMS port
// [adscodec.PortSystemService].
type SystemService struct{ d *Device }

// SystemService returns the system service of the device with a NetID. It sends
// nothing.
func (c *Client) SystemService(id ams.NetID) *SystemService {
	return &SystemService{c.Device(ams.Addr{NetID: id, Port: adscodec.PortSystemService})}
}

// Device returns the system service as a [Device], for example for
// [Device.Routes].
func (s *SystemService) Device() *Device { return s.d }

// State reads the state of the system service, with an index that changes when
// TwinCAT starts again. A device that does not have it answers with an error;
// [Device.State] has less and is always there.
func (s *SystemService) State(ctx context.Context) (adscodec.SystemState, error) {
	b, err := s.d.Read(ctx, adscodec.GroupSystemState, 0, adscodec.SystemStateLen)
	if err != nil {
		return adscodec.SystemState{}, fmt.Errorf("system state: %w", err)
	}
	st, err := adscodec.ParseSystemState(b)
	if err != nil {
		return adscodec.SystemState{}, s.d.invalid("system state", err)
	}
	return st, nil
}

// targetDescriptionLen is the most that is read of a target description. Those
// seen have less than 2 KiB.
const targetDescriptionLen = 64 << 10

// TargetDescription reads what the device says about its hardware and system,
// an XML text. Beckhoff does not publish the request; it was seen in ads-rs and
// in Beckhoff's .NET system service.
func (s *SystemService) TargetDescription(ctx context.Context) (string, error) {
	b, err := s.d.Read(ctx, adscodec.GroupTargetDescription, 1, s.d.room(targetDescriptionLen))
	if err != nil {
		return "", fmt.Errorf("target description: %w", err)
	}
	b, _, _ = bytes.Cut(b, []byte{0})
	return string(b), nil
}

// Files returns the files of the device. A path is sent as it is: the device
// resolves ".." and variables such as %TC_INSTALLPATH%, so nothing here
// confines a path to a directory.
func (s *SystemService) Files() *Files { return &Files{s.d, adscodec.FileRootGeneric} }

// BootFiles returns the files of the device with paths relative to the boot
// directory of TwinCAT. A file there can become the program that runs after the
// next start.
func (s *SystemService) BootFiles() *Files { return &Files{s.d, adscodec.FileRootBoot} }

// Files reads and changes files of a TwinCAT device. This is experimental: the
// bytes of the requests come from the source of other implementations, and no
// TwinCAT device was tested.
//
// Paths are printable ASCII with 255 bytes at most, because the encoding is not
// published. Nothing is repeated. An error of a change is a [*FileError], which
// says what is known about the file.
//
// Beckhoff documents that a write can fail without an error, for example on a
// full disk. So [Files.WriteFile] and [Files.AppendFile] read back what they wrote.
type Files struct {
	d    *Device
	root adscodec.FileRoot
}

// Errors of [Files].
var (
	// ErrFileContent reports that the device does not have the content that was
	// sent.
	ErrFileContent = errors.New("ads: the file does not have the content that was sent")
	// ErrFileChanged reports that a file changed while it was read.
	ErrFileChanged = errors.New("ads: the file changed while it was read")
	// ErrFileExists reports a file that is not replaced without Overwrite.
	ErrFileExists = errors.New("ads: the file exists")
	// ErrDirectory reports a path that is a directory and not a file.
	ErrDirectory = errors.New("ads: the path is a directory")
	// ErrSearchOpen reports a listing that ended before its last entry. The device
	// may keep the search open, because no request to end it is known.
	ErrSearchOpen = errors.New("ads: the device may keep the search open")
	// ErrFileOpen reports a file that the device may keep open: opening or closing
	// it was not confirmed.
	ErrFileOpen = errors.New("ads: the device may keep the file open")
)

// FileState says what is known about the target of a change.
type FileState int

// File states.
const (
	// FileUnchanged: no request was sent that can change the file, or the device
	// refused it with a code that means that it was not carried out.
	FileUnchanged FileState = iota
	// FileChanged: the file was changed, by this operation or in the same time.
	FileChanged
	// FileUnknown: a request that can change the file was sent, and its effect is
	// not known. An ADS error does not prove that nothing happened.
	FileUnknown
)

// String returns "unchanged", "changed" or "unknown".
func (s FileState) String() string {
	switch s {
	case FileUnchanged:
		return "unchanged"
	case FileChanged:
		return "changed"
	}
	return "unknown"
}

// Verification is how the content of a file was verified after a change.
type Verification int

// Verifications.
const (
	VerificationNone   Verification = iota // not done, or failed
	VerificationSize                       // the size only
	VerificationSHA256                     // length and SHA-256 of what was read back
)

// String returns "none", "size" or "sha256".
func (v Verification) String() string {
	switch v {
	case VerificationSize:
		return "size"
	case VerificationSHA256:
		return "sha256"
	}
	return "none"
}

// FileReport is what [Files] knows about a change.
type FileReport struct {
	// Sent counts the bytes of content in requests that were sent, or may have
	// been.
	Sent int64
	// Acknowledged counts those for which the device sent no error. It does not
	// say that they are in the file.
	Acknowledged int64
	// Verified counts those that were read back and are right.
	Verified int64
	// Verification is how the content was verified, once that succeeded.
	Verification Verification
	// SHA256 is the digest of the bytes that were sent. It is set together with
	// Verification.
	SHA256 [sha256.Size]byte
	// Target is what is known about the file that the caller named.
	Target FileState
	// Temporary is the path of a file that [Files.WriteFile] may have left behind. It
	// is not deleted when it is not certain whose file it is, or when it can be the
	// only copy of the content.
	Temporary string
}

// FileError is an error of a change, which takes several requests. Err is the
// reason why it ended, so [ErrNotSent] is about the last request only:
// Report.Target says what is known about the file.
type FileError struct {
	Op     string // "write", "append", "delete" or "rename"
	Path   string
	Report FileReport
	Err    error
}

func (e *FileError) Error() string {
	s := fmt.Sprintf("%s file %q: %v (target %s", e.Op, e.Path, e.Err, e.Report.Target)
	if e.Report.Temporary != "" {
		s += fmt.Sprintf(", temporary file %q may exist", e.Report.Temporary)
	}
	return s + ")"
}

// Unwrap returns Err.
func (e *FileError) Unwrap() error { return e.Err }

// ReadOptions are for [Files.ReadFile].
type ReadOptions struct {
	// AllowGrowing leaves out the comparison before and after, for a file that
	// is written meanwhile. It needs no listing.
	AllowGrowing bool
}

// WriteOptions are for [Files.WriteFile].
type WriteOptions struct {
	// Overwrite replaces a file that exists.
	Overwrite bool
	// VerifySizeOnly compares the size and does not read the content back. It does not
	// notice bytes that are wrong.
	VerifySizeOnly bool
}

// AppendOptions are for [Files.AppendFile].
type AppendOptions struct {
	// VerifySizeOnly is as in [WriteOptions].
	VerifySizeOnly bool
}

// RenameOptions are for [Files.RenameFile].
type RenameOptions struct {
	// Overwrite replaces a file that exists.
	Overwrite bool
}

func (f *Files) mode(m adscodec.FileMode) uint32 { return uint32(m.WithRoot(f.root)) }

func checkPath(path string, pattern bool) error {
	if err := adscodec.CheckFilePath(path, pattern); err != nil {
		return fmt.Errorf("%w: %w", ErrNotSent, err)
	}
	return nil
}

// refused reports whether err, of one request, means that it was not carried
// out. For an ADS error that is so only for codes with that published meaning;
// more are those of the request.
func refused(err error, more ...adscodec.ReturnCode) bool {
	if errors.Is(err, ErrNotSent) {
		return true
	}
	if errors.Is(err, ErrOutcomeUnknown) {
		return false
	}
	for _, code := range append(more, adscodec.CodeTargetPortNotFound, adscodec.CodeTargetMachineNotFound, adscodec.CodeServiceNotSupported, adscodec.CodeInvalidIndexGroup) {
		if errors.Is(err, code) {
			return true
		}
	}
	return false
}

// notOpened is refused for a request to open a file.
func notOpened(err error) bool {
	return refused(err, adscodec.CodeInvalidIndexOffset, adscodec.CodeNotFound, adscodec.CodeNoMoreHandles)
}

func (f *Files) open(ctx context.Context, path string, mode adscodec.FileMode) (uint32, error) {
	b, err := f.d.ReadWrite(ctx, adscodec.GroupFileOpen, f.mode(mode|adscodec.FileModeBinary), 4, []byte(path))
	if err == nil {
		var handle uint32
		if handle, err = adscodec.ParseHandle(b); err == nil {
			return handle, nil
		}
		err = f.d.invalid("open file", err)
	}
	err = noAnswer(err)
	if errors.Is(err, ErrOutcomeUnknown) && !errors.Is(err, ErrRestarted) {
		err = fmt.Errorf("%w: %w", ErrFileOpen, err)
	}
	return 0, err
}

// close closes a file also when ctx has ended: otherwise the device keeps it
// open. The time limit of a request still holds. The error does not match those
// of a request, since the operation may have another error that counts more.
func (f *Files) close(ctx context.Context, handle uint32) error {
	_, err := f.d.ReadWrite(context.WithoutCancel(ctx), adscodec.GroupFileClose, handle, 0, nil)
	if errors.Is(err, ErrRestarted) {
		return nil // the device has closed it
	}
	if err != nil {
		return fmt.Errorf("%w: close: %s", ErrFileOpen, err.Error())
	}
	return nil
}

func (f *Files) block() int {
	l := f.d.c.cfg.limits
	return max(1, min(l.FileBlock, l.FrameData-32))
}

func (f *Files) limit() int64 { return int64(f.d.c.cfg.limits.FileBytes) }

// errTooLong reports a file with more bytes than content may read.
var errTooLong = fmt.Errorf("%w: too many bytes in the file", ErrLimit)

// content reads a file from its start to its end into w.
func (f *Files) content(ctx context.Context, path string, w io.Writer, limit int64) (n int64, err error) {
	handle, err := f.open(ctx, path, adscodec.FileModeRead)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, f.close(ctx, handle)) }()
	for {
		b, err := f.d.ReadWrite(ctx, adscodec.GroupFileRead, handle, f.block(), nil)
		if err != nil {
			return n, err
		}
		if len(b) == 0 { // the end; a short answer is not
			return n, nil
		}
		if n+int64(len(b)) > limit {
			return n, fmt.Errorf("%w: more than %d", errTooLong, limit)
		}
		m, err := w.Write(b)
		n += int64(m)
		if err != nil {
			return n, fmt.Errorf("write what was read: %w", err)
		}
	}
}

// ReadFile reads a file into w, one block at a time, and returns the number of
// bytes that w took. After an error w can have a part of the file.
//
// It compares the size and the time of the last change before and after, and
// returns [ErrFileChanged] when they differ: w can then have a mixture of two
// states. Without an error it is still no snapshot: a change that leaves size and
// time as they were, or that the device shows later, is not noticed.
//
// The comparison needs the search of the device. A server that answers that it has
// no such service ([adscodec.CodeServiceNotSupported] or
// [adscodec.CodeInvalidIndexGroup]) is read without it, as with
// [ReadOptions.AllowGrowing]: the search changes nothing, and nothing is sent twice.
func (f *Files) ReadFile(ctx context.Context, path string, w io.Writer, opts ReadOptions) (int64, error) {
	ctx, _ = f.d.hold(ctx)
	fail := func(n int64, err error) (int64, error) { return n, fmt.Errorf("read file %q: %w", path, err) }
	if err := checkPath(path, false); err != nil {
		return fail(0, err)
	}
	var before adscodec.FileEntry
	compare := !opts.AllowGrowing
	if compare {
		var err error
		if before, err = f.file(ctx, path); noSearch(err) {
			compare = false
		} else if err != nil {
			return fail(0, err)
		}
	}
	n, err := f.content(ctx, path, w, f.limit())
	if err != nil {
		return fail(n, err)
	}
	if !compare {
		return n, nil
	}
	after, err := f.file(ctx, path)
	if err != nil {
		return fail(n, err)
	}
	if after.Size != before.Size || !after.Modified.Equal(before.Modified) || uint64(n) != after.Size {
		return fail(n, fmt.Errorf("%w: %d bytes before, %d read, %d after", ErrFileChanged, before.Size, n, after.Size))
	}
	return n, nil
}

// noSearch reports whether err is the answer of a server that has no search.
func noSearch(err error) bool {
	return !errors.Is(err, ErrOutcomeUnknown) && (errors.Is(err, adscodec.CodeServiceNotSupported) || errors.Is(err, adscodec.CodeInvalidIndexGroup))
}

// List returns the files and directories that match a pattern, for example
// everything in a directory for "C:\Data\*". It leaves out "." and "..", which a
// device can list, and does not look into directories.
//
// A device ends a list with [adscodec.CodeNotFound], and says the same when there
// is no such directory. So when nothing at all was listed for a pattern in a
// directory, List looks the directory up, as AdsLib does before it lists one.
// Without it the error matches [adscodec.CodeNotFound]; an empty directory is an
// empty list.
func (f *Files) List(ctx context.Context, pattern string) ([]adscodec.FileEntry, error) {
	entries, nothing, err := f.search(ctx, pattern)
	if dir, ok := directoryOf(pattern); ok && nothing && err == nil {
		if _, nothing, err = f.search(ctx, dir); nothing && err == nil {
			err = fmt.Errorf("no directory %q: %w", dir, adscodec.CodeNotFound)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("list files %q: %w", pattern, err)
	}
	return entries, nil
}

// directoryOf returns the directory of a pattern whose last part has a wildcard, such
// as "C:\Data" for "C:\Data\*.txt". It is false for a pattern without a directory,
// and for one in the root of a drive or of the device: there is nothing to look up.
func directoryOf(pattern string) (string, bool) {
	i := strings.LastIndexAny(pattern, `\/`)
	if i < 0 || !strings.ContainsAny(pattern[i:], "*?") {
		return "", false
	}
	dir := strings.TrimRight(pattern[:i], `\/`)
	return dir, dir != "" && !strings.HasSuffix(dir, ":") && !strings.ContainsAny(dir, "*?")
}

// search reads a list to its end. nothing is true when the device had no entry at
// all: the first request was answered with [adscodec.CodeNotFound].
func (f *Files) search(ctx context.Context, pattern string) (entries []adscodec.FileEntry, nothing bool, err error) {
	ctx, _ = f.d.hold(ctx)
	if err := checkPath(pattern, true); err != nil {
		return nil, false, err
	}
	offset, data := uint32(f.root), []byte(pattern)
	for n := 0; ; n++ {
		b, err := f.d.ReadWrite(ctx, adscodec.GroupFileFind, offset, adscodec.FileEntryLen, data)
		if errors.Is(err, adscodec.CodeNotFound) {
			return entries, n == 0, nil
		}
		if err = noAnswer(err); err != nil {
			if n > 0 || errors.Is(err, ErrOutcomeUnknown) {
				err = fmt.Errorf("%w: %w", ErrSearchOpen, err)
			}
			return nil, false, err
		}
		e, err := adscodec.ParseFileEntry(b)
		if err == nil && bytes.ContainsAny(e.Name, `/\`) {
			err = errors.New("a name with a separator")
		}
		switch {
		case err != nil:
			return nil, false, fmt.Errorf("%w: %w", ErrSearchOpen, f.d.invalid("list files", err))
		case n >= f.d.c.cfg.limits.FileEntries:
			return nil, false, f.d.over(fmt.Errorf("%w: %w: more than %d entries", ErrSearchOpen, ErrLimit, n))
		}
		offset, data = e.Handle, nil
		if s := string(e.Name); s != "." && s != ".." {
			entries = append(entries, e)
		}
	}
}

// Stat returns the entry of one file or directory. When there is none, the
// error matches [adscodec.CodeNotFound].
func (f *Files) Stat(ctx context.Context, path string) (adscodec.FileEntry, error) {
	err := checkPath(path, false)
	var entries []adscodec.FileEntry
	if err == nil {
		entries, _, err = f.search(ctx, path)
	}
	switch {
	case err != nil:
	case len(entries) == 1:
		return entries[0], nil
	case len(entries) == 0:
		err = adscodec.CodeNotFound
	default:
		err = f.d.invalid("list files", fmt.Errorf("%d entries for one path", len(entries)))
	}
	return adscodec.FileEntry{}, fmt.Errorf("look up %q: %w", path, err)
}

// file is Stat for something that must not be a directory.
func (f *Files) file(ctx context.Context, path string) (adscodec.FileEntry, error) {
	e, err := f.Stat(ctx, path)
	if err == nil && e.IsDir() {
		err = fmt.Errorf("%q: %w", path, ErrDirectory)
	}
	return e, err
}

// absent makes sure that nothing has a path.
func (f *Files) absent(ctx context.Context, path string) error {
	_, err := f.Stat(ctx, path)
	switch {
	case errors.Is(err, adscodec.CodeNotFound):
		return nil
	case err == nil:
		err = fmt.Errorf("%q: %w", path, ErrFileExists)
	}
	return err
}

// upload sends the content of r to an open file and closes it. The digest is of
// the blocks that were sent, so r is read once.
func (f *Files) upload(ctx context.Context, handle uint32, r io.Reader, rep *FileReport, sum hash.Hash) (err error) {
	defer func() { err = errors.Join(err, f.close(ctx, handle)) }()
	block := make([]byte, f.block())
	for {
		n, end := io.ReadFull(r, block)
		if n > 0 {
			if rep.Sent+int64(n) > f.limit() {
				return fmt.Errorf("%w: more than %d bytes to send", ErrLimit, f.limit())
			}
			_, err := f.d.ReadWrite(ctx, adscodec.GroupFileWrite, handle, 0, block[:n])
			if !errors.Is(err, ErrNotSent) {
				rep.Sent += int64(n)
				sum.Write(block[:n])
			}
			if err != nil {
				return err
			}
			rep.Acknowledged += int64(n)
		}
		switch {
		case errors.Is(end, io.EOF), errors.Is(end, io.ErrUnexpectedEOF):
			return nil
		case end != nil:
			return fmt.Errorf("read the content to send: %w", end)
		}
	}
}

// verify compares what follows the first skip bytes of a file with what was
// sent.
func (f *Files) verify(ctx context.Context, path string, skip int64, sizeOnly bool, rep *FileReport, sum hash.Hash) error {
	want := skip + rep.Sent
	if sizeOnly {
		e, err := f.file(ctx, path)
		if err != nil {
			return fmt.Errorf("verify: %w", err)
		}
		if e.Size != uint64(want) {
			return fmt.Errorf("%w: %d bytes, want %d", ErrFileContent, e.Size, want)
		}
		rep.Verification = VerificationSize
	} else {
		tail := &tailHash{skip: skip, h: sha256.New()}
		n, err := f.content(ctx, path, tail, want) // an endless file ends there
		switch {
		case errors.Is(err, errTooLong):
			return fmt.Errorf("%w: more than %d bytes", ErrFileContent, want)
		case err != nil:
			return fmt.Errorf("verify: %w", err)
		case n != want:
			return fmt.Errorf("%w: %d bytes, want %d", ErrFileContent, n, want)
		case !bytes.Equal(tail.h.Sum(nil), sum.Sum(nil)):
			return fmt.Errorf("%w: another SHA-256", ErrFileContent)
		}
		rep.Verification, rep.Verified = VerificationSHA256, rep.Sent
	}
	sum.Sum(rep.SHA256[:0])
	return nil
}

// tailHash hashes what follows the first skip bytes.
type tailHash struct {
	skip int64
	h    hash.Hash
}

func (t *tailHash) Write(p []byte) (int, error) {
	k := min(t.skip, int64(len(p)))
	t.skip -= k
	t.h.Write(p[k:])
	return len(p), nil
}

// temporaryPath returns a path in the directory of path that nobody can guess.
func temporaryPath(path string) string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // it never fails
	return path[:strings.LastIndexAny(path, `/\`)+1] + "ads-" + hex.EncodeToString(b[:]) + ".tmp"
}

// WriteFile puts the content of r into a file. It never writes to that file
// directly, since opening it for that destroys what it has: it writes a
// temporary file in the same directory, reads that back, compares length and
// SHA-256, and gives it the name. Without [WriteOptions].Overwrite the device
// refuses that when the name exists.
//
// That is a verified upload and not an atomic replacement: how a device renames
// is not published, nor when the content is safe from a loss of power. The device
// needs room for both files. Between looking for a free temporary name and
// creating the file, another program could create one with the same name, which
// has 128 random bits, and it would be overwritten.
//
// The error is a [*FileError] with the same report.
func (f *Files) WriteFile(ctx context.Context, path string, r io.Reader, opts WriteOptions) (FileReport, error) {
	ctx, _ = f.d.hold(ctx)
	var rep FileReport
	fail := func(err error) (FileReport, error) {
		return rep, &FileError{Op: "write", Path: path, Report: rep, Err: err}
	}
	temporary := temporaryPath(path)
	if err := checkPath(temporary, false); err != nil {
		return fail(err)
	}
	// The device refuses to replace a file, too. This saves the transfer.
	switch _, err := f.file(ctx, path); {
	case err == nil && !opts.Overwrite:
		return fail(ErrFileExists)
	case err != nil && !errors.Is(err, adscodec.CodeNotFound):
		return fail(err)
	}
	if err := f.absent(ctx, temporary); err != nil {
		return fail(err)
	}
	handle, err := f.open(ctx, temporary, adscodec.FileModeWrite)
	if err != nil {
		if !notOpened(err) {
			rep.Temporary = temporary // or that of somebody else
		}
		return fail(fmt.Errorf("create the temporary file: %w", err))
	}
	// From here on the temporary file is ours.
	rep.Temporary = temporary
	clean := func(err error) (FileReport, error) {
		if f.remove(context.WithoutCancel(ctx), temporary) == nil {
			rep.Temporary = ""
		}
		return fail(err)
	}
	sum := sha256.New()
	if err := f.upload(ctx, handle, r, &rep, sum); err != nil {
		return clean(err)
	}
	if err := f.verify(ctx, temporary, 0, opts.VerifySizeOnly, &rep, sum); err != nil {
		return clean(err)
	}
	if err := f.rename(ctx, temporary, path, opts.Overwrite); err != nil {
		if refused(err) {
			return clean(err)
		}
		rep.Target = FileUnknown
		return fail(err)
	}
	rep.Target, rep.Temporary = FileChanged, ""
	return rep, nil
}

// AppendFile adds the content of r to the end of a file, and creates the file when
// there is none. It changes the file directly: after an error, a part of the
// content can be in it. Then it reads the whole file, and compares its length and
// what follows the old end with what was sent. It does not compare what was in
// the file before: a change there by something else, at the same time, is not
// noticed when the length stays the same.
//
// The error is a [*FileError] with the same report.
func (f *Files) AppendFile(ctx context.Context, path string, r io.Reader, opts AppendOptions) (FileReport, error) {
	ctx, _ = f.d.hold(ctx)
	var rep FileReport
	fail := func(err error) (FileReport, error) {
		return rep, &FileError{Op: "append", Path: path, Report: rep, Err: err}
	}
	before, err := f.file(ctx, path)
	exists := err == nil
	if err != nil && !errors.Is(err, adscodec.CodeNotFound) {
		return fail(err)
	}
	if before.Size > uint64(f.limit()) {
		return fail(f.d.over(fmt.Errorf("%w: the file has %d bytes", ErrLimit, before.Size)))
	}
	// look finds out after an error whether the file is another one now.
	look := func(err error) (FileReport, error) {
		rep.Target = FileUnknown
		if exists && rep.Sent == 0 {
			rep.Target = FileUnchanged // opening does not change it
		} else if now, e := f.file(context.WithoutCancel(ctx), path); e == nil && (!exists || now.Size != before.Size) {
			rep.Target = FileChanged
		}
		return fail(err)
	}
	handle, err := f.open(ctx, path, adscodec.FileModeAppend)
	if err != nil {
		if notOpened(err) {
			return fail(err)
		}
		return look(err)
	}
	sum := sha256.New()
	if err := f.upload(ctx, handle, r, &rep, sum); err != nil {
		return look(err)
	}
	if err := f.verify(ctx, path, int64(before.Size), opts.VerifySizeOnly, &rep, sum); err != nil {
		return look(err)
	}
	if !exists || rep.Sent > 0 {
		rep.Target = FileChanged
	}
	return rep, nil
}

// DeleteFile deletes one file. It first looks at the path, and refuses a directory
// with [ErrDirectory]. The path can change between that and the request.
//
// The error is a [*FileError].
func (f *Files) DeleteFile(ctx context.Context, path string) error {
	ctx, _ = f.d.hold(ctx)
	e := &FileError{Op: "delete", Path: path}
	if _, e.Err = f.file(ctx, path); e.Err != nil {
		return e
	}
	if e.Err = f.delete(ctx, path); e.Err != nil {
		if !refused(e.Err) {
			e.Report.Target = FileUnknown
		}
		return e
	}
	return nil
}

func (f *Files) delete(ctx context.Context, path string) error {
	_, err := f.d.ReadWrite(ctx, adscodec.GroupFileDelete, f.mode(adscodec.FileModeEnableDir), 0, []byte(path))
	return err
}

// remove deletes a temporary file.
func (f *Files) remove(ctx context.Context, path string) error {
	if _, err := f.file(ctx, path); err != nil {
		return err
	}
	return f.delete(ctx, path)
}

// RenameFile gives a file another name, which can be in another directory. Both
// paths are complete. It refuses a directory with [ErrDirectory]. Without
// [RenameOptions].Overwrite the device refuses when the new name exists. How a
// device replaces a file is not published, so do not take it for atomic.
//
// The error is a [*FileError]. Its report is about both names. When the state is
// unknown, look at both before you do it again.
func (f *Files) RenameFile(ctx context.Context, from, to string, opts RenameOptions) error {
	ctx, _ = f.d.hold(ctx)
	e := &FileError{Op: "rename", Path: from}
	if e.Err = checkPath(to, false); e.Err != nil {
		return e
	}
	if _, e.Err = f.file(ctx, from); e.Err != nil {
		return e
	}
	if e.Err = f.rename(ctx, from, to, opts.Overwrite); e.Err != nil {
		if !refused(e.Err) {
			e.Report.Target = FileUnknown
		}
		return e
	}
	return nil
}

func (f *Files) rename(ctx context.Context, from, to string, overwrite bool) error {
	mode := adscodec.FileModeEnableDir
	if overwrite {
		mode |= adscodec.FileModeOverwrite
	}
	if _, err := f.d.ReadWrite(ctx, adscodec.GroupFileRename, f.mode(mode), 0, adscodec.AppendFileRename(nil, from, to)); err != nil {
		return fmt.Errorf("rename to %q: %w", to, err)
	}
	return nil
}
