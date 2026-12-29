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

	Open       int   // open files of a connection, all its clients together; 64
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
//
// The limits count files by name. A file with more than one name (hard links)
// can be read only: clients cannot write to it, delete it, rename it or put
// another one in its place, and get [adscodec.CodeInvalidAccess].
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
// Files and listings that clients have open are closed, also when f is the same
// as before: their handles are not valid any more. A request that already runs is
// carried out with the files from before.
//
// This is experimental: the bytes of the requests come from the source of other
// implementations.
func (s *Server) ServeFiles(f *Files) error {
	old, err := s.setFiles(f)
	if old != nil {
		old.end()
	}
	return err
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
	if o.idle() {
		_ = o.finish()
	}
}

// idle notes that no request uses the file any more, and reports whether it was closed
// meanwhile.
func (o *openFile) idle() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.busy = false
	return o.closed
}

// close notes that the file is closed, and reports whether it is the first to say so
// while no request uses the file.
func (o *openFile) close() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	first := !o.closed && !o.busy
	o.closed = true
	return first
}

// release closes the file, or leaves that to the request that uses it. It does
// not wait for one.
func (o *openFile) release() {
	if o.close() {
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

// served is a store from one call of ServeFiles to the next. The files and
// searches that clients have open belong to it, and end with it.
type served struct {
	*Files
	mu    sync.Mutex
	ended bool
	conns map[*conn]*fileHandles
	links map[*link]*fileCount // of the connections that have any
}

// fileCount is how many files and searches the clients of one connection have
// together: the limits are for the connection, whatever addresses it speaks for.
type fileCount struct{ files, searches int }

// fileHandles are the files and searches of one client at one device. A file
// is nil while it is being opened.
type fileHandles struct {
	files    map[uint32]*openFile
	searches map[uint32]*search
	of       *fileCount // of its connection
}

func filesOf(h *fileHandles) (map[uint32]*openFile, *int)  { return h.files, &h.of.files }
func searchesOf(h *fileHandles) (map[uint32]*search, *int) { return h.searches, &h.of.searches }

func (h *fileHandles) release() {
	for _, o := range h.files {
		if o != nil {
			o.release()
		}
	}
	for _, s := range h.searches {
		s.release()
	}
}

// end closes everything that clients have open. A request that runs goes on
// with its file, which is closed after it.
func (s *served) end() {
	for _, h := range s.endAll() {
		h.release()
	}
}

func (s *served) endAll() map[*conn]*fileHandles {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended = true
	conns := s.conns
	s.conns, s.links = nil, nil
	return conns
}

// take forgets a client, and returns what it had open.
func (s *served) take(c *conn) *fileHandles {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.conns[c]
	if h != nil {
		h.of.files -= len(h.files)
		h.of.searches -= len(h.searches)
		s.forgetLocked(c)
	}
	return h
}

// releaseFiles closes what the client has open, when it has ended
// or the device has left its router. finished has to say so already.
func (c *conn) releaseFiles() {
	s := c.s.servedFiles()
	if s == nil {
		return // ServeFiles has closed everything
	}
	if h := s.take(c); h != nil {
		h.release()
	}
}

// forgetLocked forgets a client that has nothing, and its connection when that has
// nothing either.
func (s *served) forgetLocked(c *conn) {
	delete(s.conns, c)
	if n := s.links[c.link]; n != nil && n.files+n.searches == 0 {
		delete(s.links, c.link)
	}
}

func (c *conn) finished() bool { return c.left() || c.ctx.Err() != nil }

// The handle of a file is a UINT in the library of TwinCAT, so it has 16 bits.
// The lowest numbers are roots in a search.
const firstFileHandle, lastFileHandle = 0x100, math.MaxUint16

// addHandle gives v a number. A file gets one before it is opened, with nil for
// v: a client that is told that there is no handle can rely on it that nothing
// happened.
//
// The limit is for the connection: a client is one of its addresses, and a
// connection can speak for many.
func addHandle[T any](s *served, c *conn, of func(*fileHandles) (map[uint32]*T, *int), limit int, v *T) (uint32, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended || c.finished() {
		return 0, false
	}
	h := s.conns[c]
	if h == nil {
		count := s.links[c.link]
		if count == nil {
			count = &fileCount{}
		}
		h = &fileHandles{map[uint32]*openFile{}, map[uint32]*search{}, count}
	}
	m, count := of(h)
	if *count >= min(limit, lastFileHandle-firstFileHandle) {
		return 0, false
	}
	for {
		n := firstFileHandle + c.lastFile.Add(1)%(lastFileHandle-firstFileHandle+1)
		if _, taken := m[n]; !taken {
			m[n], s.conns[c], s.links[c.link] = v, h, h.of
			*count++
			return n, true
		}
	}
}

// setFile gives a number its file. It returns false when everything of the client
// was released since.
func (s *served) setFile(c *conn, handle uint32, o *openFile) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := s.conns[c]
	if h != nil {
		h.files[handle] = o
	}
	return h != nil
}

// getHandle returns nil for a number that is not in use.
func getHandle[T any](s *served, c *conn, of func(*fileHandles) (map[uint32]*T, *int), handle uint32) *T {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.conns[c]; h != nil {
		m, _ := of(h)
		return m[handle]
	}
	return nil
}

func dropHandle[T any](s *served, c *conn, of func(*fileHandles) (map[uint32]*T, *int), handle uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.conns[c]; h != nil {
		m, count := of(h)
		if _, has := m[handle]; has {
			delete(m, handle)
			*count--
		}
		if len(h.files)+len(h.searches) == 0 {
			s.forgetLocked(c) // or it would stay when the client is forgotten
		}
	}
}

// fileRequest answers a request to an index group of files. It returns true
// when a handler took over the body.
func (c *conn) fileRequest(h ams.Header, f *served, r adscodec.ReadWriteRequest) bool {
	var do func(Request) ([]byte, error)
	change := false
	held := int64(h.Length) // a read adds its buffer
	switch mode := adscodec.FileMode(r.Offset); r.Group {
	case adscodec.GroupFileOpen:
		change = mode&(adscodec.FileModeWrite|adscodec.FileModeAppend|adscodec.FileModePlus) != 0
		do = func(r Request) ([]byte, error) { return c.openFile(f, mode, r) }
	case adscodec.GroupFileClose:
		do = func(r Request) ([]byte, error) { return c.closeFile(f, r) }
	case adscodec.GroupFileRead:
		do = func(r Request) ([]byte, error) { return c.readFile(f, r, &held) }
	case adscodec.GroupFileWrite:
		change = true
		do = func(r Request) ([]byte, error) { return c.writeFile(f, r) }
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
	return c.handleHolding(h, &held, handler, adscodec.CodeServiceNotSupported, change, Request{Group: r.Group, Offset: r.Offset, ReadLength: c.readLength(r.ReadLength), Data: r.Data})
}

func (c *conn) openFile(f *served, mode adscodec.FileMode, r Request) ([]byte, error) {
	if r.ReadLength < 4 {
		return nil, adscodec.CodeInvalidSize
	}
	handle, ok := addHandle(f, c, filesOf, f.opts.Open, nil)
	if !ok {
		return nil, adscodec.CodeNoMoreHandles
	}
	o, err := f.openFile(mode, r.Data)
	if err != nil {
		dropHandle(f, c, filesOf, handle)
		return nil, err
	}
	if !f.setFile(c, handle, o) {
		o.release()
		// The file can be empty or new by now, so this is no code that a client may
		// take for a request that was not carried out.
		return nil, adscodec.CodeDeviceError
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
	if len(p) > adscodec.MaxFilePath { // before anything is made of it
		p = nil
	}
	s := strings.ReplaceAll(string(p), `\`, "/")
	// A colon is for drives and data streams, which the directory does not have.
	if s == "" || strings.ContainsAny(s, "\x00:") || slices.Contains(strings.Split(s, "/"), "..") {
		return "", adscodec.CodeNotFound
	}
	// A control character is in no name of a program, and would write to the terminal
	// or the log of who lists the directory. A byte from 0x80 that is no UTF-8 is a
	// letter of a code page, and stays.
	if strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r >= 0x7F && r <= 0x9F }) {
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
	if err == nil && o.write {
		err = f.oneName(name, o.info)
	}
	if err == nil {
		o.size = o.info.Size()
		if mode&adscodec.FileModeWrite != 0 {
			if err = o.file.Truncate(0); err == nil {
				f.bytes, o.size = max(0, f.bytes-o.size), 0
			}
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
func (c *conn) takeFile(f *served, handle uint32) (*openFile, error) {
	o := getHandle(f, c, filesOf, handle)
	if o == nil {
		return nil, adscodec.CodeInvalidIndexOffset
	}
	return o, o.begin()
}

func (c *conn) closeFile(f *served, r Request) ([]byte, error) {
	o, err := c.takeFile(f, r.Offset)
	if err != nil {
		return nil, err
	}
	dropHandle(f, c, filesOf, r.Offset)
	o.close() // nobody finds it any more
	return nil, fileCode(o.finish())
}

// maxFileRead is the most bytes in the answer to one read. A client has to
// expect a short answer.
const maxFileRead = 1 << 20

// readFile adds the memory of its buffer to held, which is given back when the
// answer is made.
func (c *conn) readFile(f *served, r Request, held *int64) ([]byte, error) {
	o, err := c.takeFile(f, r.Offset)
	if err != nil {
		return nil, err
	}
	defer o.end()
	if !o.read {
		return nil, adscodec.CodeInvalidAccess
	}
	info, err := o.file.Stat() // another program can make it longer
	if err != nil {
		return nil, fileCode(err)
	}
	size := max(0, min(int64(r.ReadLength), maxFileRead, info.Size()-o.at))
	room, ok := c.h.held(size)
	defer room.free()
	if !ok {
		return nil, adscodec.CodeNoMemory
	}
	*held += room.pass() // the handler gives it back with what it has
	b := make([]byte, size)
	n, err := o.file.ReadAt(b, o.at)
	o.at += int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fileCode(err)
	}
	return b[:n], nil
}

func (c *conn) writeFile(f *served, r Request) ([]byte, error) {
	o, err := c.takeFile(f, r.Offset)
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
	if !o.f.grow(grow, o.f.opts.TotalBytes) {
		return adscodec.CodeNoMemory
	}
	var n int
	var err error
	if o.atEnd {
		n, err = o.file.Write(b)
	} else {
		n, err = o.file.WriteAt(b, at)
	}
	o.at = at + int64(n)
	o.f.grow(max(0, o.at-o.size)-grow, math.MaxInt64)
	o.size = max(o.size, o.at)
	return err
}

// grow counts n more bytes in the directory, unless it has more than most then.
func (f *Files) grow(n, most int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.bytes+n > most {
		return false
	}
	f.bytes += n
	return true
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

// free returns the entry of a file that no client has open and that has one
// name, or nil when nothing has the name. f.mu is held.
func (f *Files) free(name string) (os.FileInfo, error) {
	info, err := f.regular(name)
	if err != nil || info == nil {
		return nil, err
	}
	if f.inUse(info, false) {
		return nil, adscodec.CodeBusy
	}
	return info, f.oneName(name, info)
}

// oneName refuses a file with more than one name, which clients can only read.
// The limits count files by name: taking one name away would give back room that
// the other still needs.
func (f *Files) oneName(name string, info os.FileInfo) error {
	n, err := links(f.root, name, info)
	if err == nil && n > 1 {
		err = adscodec.CodeInvalidAccess
	}
	return err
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

func (c *conn) find(f *served, r Request) ([]byte, error) {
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
		if handle, ok = addHandle(f, c, searchesOf, f.opts.Searches, s); !ok {
			s.release()
			return nil, adscodec.CodeNoMoreHandles
		}
	} else if s = getHandle(f, c, searchesOf, handle); s == nil {
		return nil, adscodec.CodeInvalidIndexOffset
	}
	b, err := s.next(f.Files, handle)
	if err != nil { // also at the end
		dropHandle(f, c, searchesOf, handle)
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
			entry.Size = uint64(max(info.Size(), 0))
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

// setFiles makes f what the server serves, and returns what it served before.
func (s *Server) setFiles(f *Files) (*served, error) {
	s.deviceMu.Lock()
	defer s.deviceMu.Unlock()
	for id := range s.groups {
		if f != nil && fileGroup(id) {
			return nil, fmt.Errorf("ads: index group %d has a handler", id)
		}
	}
	old := s.files
	s.files = nil
	if f != nil {
		s.files = &served{Files: f, conns: map[*conn]*fileHandles{}, links: map[*link]*fileCount{}}
	}
	return old, nil
}
