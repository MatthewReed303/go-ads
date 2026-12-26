// SPDX-License-Identifier: MIT

package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/otfabric/go-ads/adscodec"
	"github.com/otfabric/go-ads/ams"
)

// FileOptions says what clients may do with [Files]. They may always read.
type FileOptions struct {
	// Write lets clients create files, replace and append to them, and rename
	// them.
	Write bool
	// Delete lets clients delete files. The uploads of package client remove
	// their temporary file after an error, and need it for that.
	Delete bool
	// Boot is the directory for paths that are relative to the boot directory of
	// TwinCAT, for example "Boot". Without it they are refused.
	Boot string

	// The limits. A zero one means the default.

	Open       int   // open files of a connection; 64
	Searches   int   // listings that a connection has not read to the end; 16
	FileBytes  int64 // bytes of one file that is written; 1 GiB
	TotalBytes int64 // bytes of all files in the directory after a write; 4 GiB
	TotalFiles int   // files in the directory after creating one; 10,000
}

// Files is a directory whose files clients can use, as those of the system
// service of TwinCAT; see [Server.ServeFiles]. It is opened with [os.Root], so
// no path leads out of it. It uses regular files only.
//
// One client can write to a file, or any number can read it. Meanwhile it
// cannot be opened in the other way, renamed or deleted: the client gets
// [adscodec.CodeBusy]. That holds for clients of all servers with the same
// Files, but not for other programs. Files that those add or remove are not
// counted against the limits.
type Files struct {
	root *os.Root
	opts FileOptions

	mu    sync.Mutex // for everything but the bytes of a file
	open  map[*openFile]struct{}
	bytes int64
	files int
}

// OpenFiles opens a directory for clients. It counts what the directory has.
func OpenFiles(dir string, opts FileOptions) (*Files, error) {
	opts.Open = cmp.Or(opts.Open, 64)
	opts.Searches = cmp.Or(opts.Searches, 16)
	opts.FileBytes = cmp.Or(opts.FileBytes, 1<<30)
	opts.TotalBytes = cmp.Or(opts.TotalBytes, 4<<30)
	opts.TotalFiles = cmp.Or(opts.TotalFiles, 10_000)
	if min(int64(opts.Open), int64(opts.Searches), opts.FileBytes, opts.TotalBytes, int64(opts.TotalFiles)) < 0 {
		return nil, errors.New("ads: a limit of the files is negative")
	}
	if opts.Boot != "" && !filepath.IsLocal(opts.Boot) {
		return nil, fmt.Errorf("ads: the boot directory %q is not inside the directory of the files", opts.Boot)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("ads: files: %w", err)
	}
	f := &Files{root: root, opts: opts, open: map[*openFile]struct{}{}}
	err = fs.WalkDir(root.FS(), ".", func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		if err == nil {
			f.bytes += info.Size()
			f.files++
		}
		return err
	})
	if err != nil {
		_ = root.Close()
		return nil, fmt.Errorf("ads: files: %w", err)
	}
	return f, nil
}

// Close closes the directory. Requests after it are refused, and files that are
// open stay so until their client closes them or its connection ends.
func (f *Files) Close() error { return f.root.Close() }

// ServeFiles gives clients the files in f, or takes them away with nil. TwinCAT
// has them at AMS port [adscodec.PortSystemService].
//
// This is experimental: the bytes of the requests come from the source of other
// implementations.
func (s *Server) ServeFiles(f *Files) error {
	s.deviceMu.Lock()
	defer s.deviceMu.Unlock()
	for id := range s.groups {
		if f != nil && fileGroup(id) {
			return fmt.Errorf("ads: index group %d has a handler", id)
		}
	}
	s.files = f
	return nil
}

// fileGroup tells the index groups of files, those included that are not
// supported.
func fileGroup(id uint32) bool {
	return id >= adscodec.GroupFileOpen && id <= adscodec.GroupFileFind
}

// openFile is a file that a client has open.
type openFile struct {
	f            *Files
	file         *os.File
	info         os.FileInfo // to know the file by another name
	read, write  bool
	atEnd        bool // every write goes there
	at, size     int64
	mu           sync.Mutex
	busy, closed bool
}

// begin takes the file for one request. An error is the answer to the client.
func (o *openFile) begin() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch {
	case o.closed:
		return adscodec.CodeInvalidIndexOffset
	case o.busy:
		return adscodec.CodeBusy
	}
	o.busy = true
	return nil
}

func (o *openFile) end() {
	o.mu.Lock()
	o.busy = false
	closed := o.closed
	o.mu.Unlock()
	if closed {
		_ = o.finish()
	}
}

// release closes the file, or leaves that to the request that uses it. It does
// not wait for one.
func (o *openFile) release() {
	o.mu.Lock()
	first := !o.closed && !o.busy
	o.closed = true
	o.mu.Unlock()
	if first {
		_ = o.finish()
	}
}

func (o *openFile) finish() error {
	var err error
	if o.write {
		err = o.file.Sync() // shows errors that a write did not
	}
	err = errors.Join(err, o.file.Close())
	o.f.mu.Lock()
	defer o.f.mu.Unlock()
	delete(o.f.open, o)
	return err
}

// search is a listing that a client has not read to its end.
type search struct {
	dir     *os.File // nil for a pattern without * and ?
	in      string
	pattern string
	entries []fs.DirEntry
	mu      sync.Mutex
}

func (s *search) release() {
	if s.dir != nil {
		_ = s.dir.Close() // it does not wait for a read either
	}
}

// fileHandles are the files and searches of one connection to one device.
type fileHandles struct {
	mu       sync.Mutex
	gone     bool
	files    map[uint32]*openFile
	searches map[uint32]*search
}

// release closes everything, when the connection ends or the device leaves its
// router.
func (h *fileHandles) release() {
	h.mu.Lock()
	h.gone = true
	files, searches := h.files, h.searches
	h.files, h.searches = nil, nil
	h.mu.Unlock()
	for _, o := range files {
		o.release()
	}
	for _, s := range searches {
		s.release()
	}
}

// The handle of a file is a UINT in the library of TwinCAT, so it has 16 bits.
// The lowest numbers are roots in a search.
const firstFileHandle, lastFileHandle = 0x100, math.MaxUint16

func addHandle[T any](h *fileHandles, to *map[uint32]T, limit int, last *atomic.Uint32, v T) (uint32, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.gone || len(*to) >= min(limit, lastFileHandle-firstFileHandle) {
		return 0, false
	}
	if *to == nil {
		*to = map[uint32]T{}
	}
	for {
		n := firstFileHandle + last.Add(1)%(lastFileHandle-firstFileHandle+1)
		if _, taken := (*to)[n]; !taken {
			(*to)[n] = v
			return n, true
		}
	}
}

// fileRequest answers a request to an index group of files. It returns true
// when a handler took over the body.
func (c *conn) fileRequest(h ams.Header, f *Files, r adscodec.ReadWriteRequest) bool {
	var do func(Request) ([]byte, error)
	change := false
	switch mode := adscodec.FileMode(r.Offset); r.Group {
	case adscodec.GroupFileOpen:
		change = mode&(adscodec.FileModeWrite|adscodec.FileModeAppend|adscodec.FileModePlus) != 0
		do = func(r Request) ([]byte, error) { return c.openFile(f, mode, r) }
	case adscodec.GroupFileClose:
		do = c.closeFile
	case adscodec.GroupFileRead:
		do = c.readFile
	case adscodec.GroupFileWrite:
		change, do = true, c.writeFile
	case adscodec.GroupFileDelete:
		change = true
		do = func(r Request) ([]byte, error) { return nil, f.delete(mode, r.Data) }
	case adscodec.GroupFileRename:
		change = true
		do = func(r Request) ([]byte, error) { return nil, f.rename(mode, r.Data) }
	case adscodec.GroupFileFind:
		do = func(r Request) ([]byte, error) { return c.find(f, r) }
	}
	var handler Handler
	if do != nil {
		handler = func(_ context.Context, r Request) ([]byte, error) { return do(r) }
	}
	return c.handle(h, handler, adscodec.CodeServiceNotSupported, change, Request{Group: r.Group, Offset: r.Offset, ReadLength: c.readLength(r.ReadLength), Data: r.Data})
}

func (c *conn) openFile(f *Files, mode adscodec.FileMode, r Request) ([]byte, error) {
	if r.ReadLength < 4 {
		return nil, adscodec.CodeInvalidSize
	}
	c.files.mu.Lock()
	full := len(c.files.files) >= f.opts.Open
	c.files.mu.Unlock()
	if full { // before a file is emptied or created
		return nil, adscodec.CodeNoMoreHandles
	}
	o, err := f.openFile(mode, r.Data)
	if err != nil {
		return nil, err
	}
	handle, ok := addHandle(&c.files, &c.files.files, f.opts.Open, &c.lastFile, o)
	if !ok {
		o.release()
		return nil, adscodec.CodeNoMoreHandles
	}
	return adscodec.AppendHandle(nil, handle), nil
}

// name returns the path below the root for one that a client sent.
func (f *Files) name(root adscodec.FileRoot, p []byte) (string, error) {
	base := "."
	switch root {
	case 0, adscodec.FileRootGeneric: // AdsLib and ads-rs send 0
	case adscodec.FileRootBoot:
		if f.opts.Boot == "" {
			return "", adscodec.CodeInvalidIndexOffset
		}
		base = filepath.ToSlash(f.opts.Boot)
	default:
		return "", adscodec.CodeInvalidIndexOffset
	}
	s := strings.ReplaceAll(string(p), `\`, "/")
	// A colon is for drives and data streams, which the directory does not have.
	if s == "" || len(s) > adscodec.MaxFilePath || strings.ContainsAny(s, "\x00:") || slices.Contains(strings.Split(s, "/"), "..") {
		return "", adscodec.CodeNotFound
	}
	return path.Join(base, s), nil
}

// fileCode returns the code for an error of the file system. The client does
// not get its text, which can have a path of this machine.
func fileCode(err error) error {
	var code adscodec.ReturnCode
	switch {
	case err == nil:
		return nil
	case errors.As(err, &code):
		return code
	case errors.Is(err, fs.ErrNotExist):
		return adscodec.CodeNotFound
	case errors.Is(err, fs.ErrExist):
		return adscodec.CodeExists
	case errors.Is(err, fs.ErrPermission):
		return adscodec.CodeAccessDenied
	}
	return adscodec.CodeDeviceError
}

// regular returns the entry of a regular file, or nil when nothing has the name.
func (f *Files) regular(name string) (os.FileInfo, error) {
	info, err := f.root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return onlyRegular(info, err)
}

func onlyRegular(info os.FileInfo, err error) (os.FileInfo, error) {
	if err == nil && !info.Mode().IsRegular() {
		err = adscodec.CodeInvalidAccess
	}
	return info, err
}

// inUse reports whether a client has the file open; for reading does not count
// when the caller wants to read, too. f.mu is held.
func (f *Files) inUse(info os.FileInfo, read bool) bool {
	for o := range f.open {
		if (o.write || !read) && os.SameFile(o.info, info) {
			return true
		}
	}
	return false
}

func (f *Files) openFile(mode adscodec.FileMode, p []byte) (*openFile, error) {
	name, err := f.name(mode.Root(), p)
	if err != nil {
		return nil, err
	}
	o := &openFile{f: f}
	var flags int
	plus := mode&adscodec.FileModePlus != 0
	// Text mode would have to change line ends. The flag for directories that are
	// missing is always sent by AdsLib and ads-rs. They are not created here.
	switch mode & 0xFFFF &^ (adscodec.FileModePlus | adscodec.FileModeEnsureDir) {
	case adscodec.FileModeRead | adscodec.FileModeBinary:
		o.read, o.write = true, plus
		if plus {
			flags = os.O_RDWR
		}
	case adscodec.FileModeWrite | adscodec.FileModeBinary:
		o.read, o.write = plus, true
		flags = os.O_RDWR | os.O_CREATE
	case adscodec.FileModeAppend | adscodec.FileModeBinary:
		o.read, o.write, o.atEnd = plus, true, true
		flags = os.O_RDWR | os.O_CREATE | os.O_APPEND
	default:
		return nil, adscodec.CodeInvalidIndexOffset
	}
	if o.write && !f.opts.Write {
		return nil, adscodec.CodeAccessDenied
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	info, err := f.regular(name)
	switch {
	case err != nil:
		return nil, fileCode(err)
	case info == nil && flags&os.O_CREATE == 0:
		return nil, adscodec.CodeNotFound
	case info == nil && f.files >= f.opts.TotalFiles:
		return nil, adscodec.CodeNoMemory
	case info != nil && f.inUse(info, !o.write):
		return nil, adscodec.CodeBusy
	}
	o.file, err = f.root.OpenFile(name, flags, 0o600)
	if err == nil { // it can be another one than a moment ago
		o.info, err = onlyRegular(o.file.Stat())
	}
	if err == nil {
		o.size = o.info.Size()
		if mode&adscodec.FileModeWrite != 0 {
			err = o.file.Truncate(0)
			f.bytes, o.size = max(0, f.bytes-o.size), 0
		}
	}
	if err != nil {
		_ = o.file.Close() // nil is fine
		return nil, fileCode(err)
	}
	if info == nil {
		f.files++
	}
	f.open[o] = struct{}{}
	return o, nil
}

// takeFile returns the open file with a handle, taken for one request.
func (c *conn) takeFile(handle uint32) (*openFile, error) {
	c.files.mu.Lock()
	o := c.files.files[handle]
	c.files.mu.Unlock()
	if o == nil {
		return nil, adscodec.CodeInvalidIndexOffset
	}
	return o, o.begin()
}

func (c *conn) closeFile(r Request) ([]byte, error) {
	o, err := c.takeFile(r.Offset)
	if err != nil {
		return nil, err
	}
	c.files.mu.Lock()
	delete(c.files.files, r.Offset)
	c.files.mu.Unlock()
	o.mu.Lock()
	o.closed = true // nobody finds it any more
	o.mu.Unlock()
	return nil, fileCode(o.finish())
}

// maxFileRead is the most bytes in the answer to one read. A client has to
// expect a short answer.
const maxFileRead = 1 << 20

func (c *conn) readFile(r Request) ([]byte, error) {
	o, err := c.takeFile(r.Offset)
	if err != nil {
		return nil, err
	}
	defer o.end()
	if !o.read {
		return nil, adscodec.CodeInvalidAccess
	}
	info, err := o.file.Stat() // another program can make it longer
	var b []byte
	var n int
	if err == nil {
		b = make([]byte, max(0, min(int64(r.ReadLength), maxFileRead, info.Size()-o.at)))
		n, err = o.file.ReadAt(b, o.at)
	}
	o.at += int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fileCode(err)
	}
	return b[:n], nil
}

func (c *conn) writeFile(r Request) ([]byte, error) {
	o, err := c.takeFile(r.Offset)
	if err != nil {
		return nil, err
	}
	defer o.end()
	if !o.write {
		return nil, adscodec.CodeInvalidAccess
	}
	return nil, fileCode(o.append(r.Data))
}

// append writes b at the position, or at the end for a file opened that way.
func (o *openFile) append(b []byte) error {
	at := o.at
	if o.atEnd {
		at = o.size
	}
	end := at + int64(len(b))
	if end > o.f.opts.FileBytes {
		return adscodec.CodeNoMemory
	}
	// The room is taken first, so that two files cannot both have the last of it.
	grow := max(0, end-o.size)
	o.f.mu.Lock()
	if o.f.bytes+grow > o.f.opts.TotalBytes {
		o.f.mu.Unlock()
		return adscodec.CodeNoMemory
	}
	o.f.bytes += grow
	o.f.mu.Unlock()
	var n int
	var err error
	if o.atEnd {
		n, err = o.file.Write(b)
	} else {
		n, err = o.file.WriteAt(b, at)
	}
	o.at = at + int64(n)
	o.f.mu.Lock()
	o.f.bytes -= grow - max(0, o.at-o.size)
	o.f.mu.Unlock()
	o.size = max(o.size, o.at)
	return err
}

func (f *Files) delete(mode adscodec.FileMode, p []byte) error {
	name, err := f.name(mode.Root(), p)
	if err != nil {
		return err
	}
	// AdsLib sends the flag for reading, too.
	if mode&0xFFFF&^(adscodec.FileModeRead|adscodec.FileModeEnableDir) != 0 {
		return adscodec.CodeInvalidIndexOffset
	}
	if !f.opts.Delete {
		return adscodec.CodeAccessDenied
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	info, err := f.free(name)
	if err == nil && info == nil {
		err = adscodec.CodeNotFound
	}
	if err == nil {
		err = f.root.Remove(name)
	}
	if err == nil {
		f.forget(info)
	}
	return fileCode(err)
}

// free returns the entry of a file that no client has open, or nil when nothing
// has the name. f.mu is held.
func (f *Files) free(name string) (os.FileInfo, error) {
	info, err := f.regular(name)
	if err == nil && info != nil && f.inUse(info, false) {
		err = adscodec.CodeBusy
	}
	return info, err
}

// forget takes a file that is gone out of the count. f.mu is held.
func (f *Files) forget(info os.FileInfo) {
	f.bytes = max(0, f.bytes-info.Size())
	f.files = max(0, f.files-1)
}

func (f *Files) rename(mode adscodec.FileMode, p []byte) error {
	a, b, err := adscodec.ParseFileRename(p)
	if err != nil {
		return adscodec.CodeInvalidData
	}
	from, err := f.name(mode.Root(), []byte(a))
	if err != nil {
		return err
	}
	to, err := f.name(mode.Root(), []byte(b))
	if err != nil {
		return err
	}
	overwrite := mode&adscodec.FileModeOverwrite != 0
	if mode&0xFFFF&^(adscodec.FileModeOverwrite|adscodec.FileModeEnableDir) != 0 {
		return adscodec.CodeInvalidIndexOffset
	}
	if !f.opts.Write {
		return adscodec.CodeAccessDenied
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	info, err := f.free(from)
	if err == nil && info == nil {
		err = adscodec.CodeNotFound
	}
	if err != nil {
		return fileCode(err)
	}
	if overwrite {
		old, err := f.free(to)
		if err == nil {
			err = f.root.Rename(from, to)
		}
		if err == nil && old != nil && !os.SameFile(old, info) {
			f.forget(old)
		}
		return fileCode(err)
	}
	// A rename replaces a file that exists, and looking before it would leave a
	// gap. A link does not: it fails when the name exists. Where the file system
	// has no links, this fails too, and nothing falls back to the other way.
	if err := f.root.Link(from, to); err != nil {
		return fileCode(err)
	}
	if err := f.root.Remove(from); err != nil {
		return fileCode(errors.Join(err, f.root.Remove(to))) // the file keeps its old name
	}
	return nil
}

func (c *conn) find(f *Files, r Request) ([]byte, error) {
	if r.ReadLength < adscodec.FileEntryLen-2 { // AdsLib asks without the padding
		return nil, adscodec.CodeInvalidSize
	}
	handle := r.Offset
	var s *search
	if len(r.Data) > 0 {
		var err error
		if s, err = f.search(adscodec.FileRoot(r.Offset), r.Data); err != nil {
			return nil, err
		}
		var ok bool
		if handle, ok = addHandle(&c.files, &c.files.searches, f.opts.Searches, &c.lastFile, s); !ok {
			s.release()
			return nil, adscodec.CodeNoMoreHandles
		}
	} else {
		c.files.mu.Lock()
		s = c.files.searches[handle]
		c.files.mu.Unlock()
		if s == nil {
			return nil, adscodec.CodeInvalidIndexOffset
		}
	}
	b, err := s.next(f, handle)
	if err != nil { // also at the end
		c.files.mu.Lock()
		delete(c.files.searches, handle)
		c.files.mu.Unlock()
		s.release()
		return nil, fileCode(err)
	}
	return b[:min(len(b), r.ReadLength)], nil
}

func (f *Files) search(root adscodec.FileRoot, p []byte) (*search, error) {
	name, err := f.name(root, p)
	if err != nil {
		return nil, err
	}
	dir, pattern := path.Split(name)
	s := &search{in: path.Clean(dir), pattern: pattern}
	if strings.ContainsAny(dir, "*?") {
		return nil, adscodec.CodeNotFound
	}
	if !strings.ContainsAny(pattern, "*?") {
		info, err := f.root.Lstat(name)
		if err != nil {
			return nil, fileCode(err)
		}
		s.entries = []fs.DirEntry{fs.FileInfoToDirEntry(info)}
		s.pattern = "*"
		return s, nil
	}
	if info, err := f.root.Stat(s.in); err != nil || !info.IsDir() { // a pipe would block
		return nil, adscodec.CodeNotFound
	}
	if s.dir, err = f.root.Open(s.in); err != nil {
		return nil, fileCode(err)
	}
	return s, nil
}

// next returns the next entry, encoded. A name that a client cannot use is left
// out, and so is everything but files and directories.
func (s *search) next(f *Files, handle uint32) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if len(s.entries) == 0 {
			if s.dir == nil {
				return nil, adscodec.CodeNotFound
			}
			var err error
			if s.entries, err = s.dir.ReadDir(64); err != nil {
				if errors.Is(err, io.EOF) {
					err = adscodec.CodeNotFound
				}
				return nil, err
			}
			continue
		}
		e := s.entries[0]
		s.entries = s.entries[1:]
		if !matches(s.pattern, e.Name()) || strings.ContainsAny(e.Name(), `\:`) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.IsDir() && !info.Mode().IsRegular() {
			continue // gone since, or a link
		}
		entry := adscodec.FileEntry{Handle: handle, Attributes: adscodec.FileAttributes(info.IsDir(), !f.opts.Write), Modified: info.ModTime(), Name: []byte(info.Name())}
		if !info.IsDir() {
			entry.Size = uint64(info.Size())
		}
		if b, err := entry.Append(nil); err == nil {
			return b, nil
		}
	}
}

// matches reports whether a name fits a pattern, in which * stands for any
// characters and ? for one. As in Windows, *.* fits every name.
func matches(pattern, name string) bool {
	if pattern == "*.*" {
		return true
	}
	p, n := 0, 0
	star, from := -1, 0
	for n < len(name) {
		switch {
		case p < len(pattern) && pattern[p] == '*':
			star, from = p, n
			p++
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == name[n]):
			p++
			n++
		case star >= 0:
			from++
			p, n = star+1, from
		default:
			return false
		}
	}
	return strings.Trim(pattern[p:], "*") == ""
}
