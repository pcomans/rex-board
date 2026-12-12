// Package fsevents follows file changes under a folder with macOS's FSEvents:
// the kernel collects them, so following costs nothing while nothing
// changes. It's the only part of rex-board in C.
package fsevents

/*
#cgo LDFLAGS: -framework CoreServices
#include <CoreServices/CoreServices.h>
#include <stdint.h>

extern void goChanged(uintptr_t handle, size_t n, char **paths);

static void changed(ConstFSEventStreamRef s, void *info, size_t n, void *paths,
                    const FSEventStreamEventFlags flags[], const FSEventStreamEventId ids[]) {
	goChanged((uintptr_t)info, n, (char **)paths);
}

// follow starts a stream over path that reports changes from now on,
// delivering them on a queue of its own at most every latency seconds.
static FSEventStreamRef follow(uintptr_t handle, const char *path, double latency) {
	CFStringRef p = CFStringCreateWithCString(NULL, path, kCFStringEncodingUTF8);
	if (p == NULL) return NULL;
	CFArrayRef paths = CFArrayCreate(NULL, (const void **)&p, 1, &kCFTypeArrayCallBacks);
	CFRelease(p);
	FSEventStreamContext ctx = {0, (void *)handle, NULL, NULL, NULL};
	FSEventStreamRef s = FSEventStreamCreate(NULL, changed, &ctx, paths, kFSEventStreamEventIdSinceNow,
	                                         latency, kFSEventStreamCreateFlagFileEvents);
	CFRelease(paths);
	if (s == NULL) return NULL;
	FSEventStreamSetDispatchQueue(s, dispatch_queue_create("rex-board.fsevents", NULL));
	if (!FSEventStreamStart(s)) {
		FSEventStreamInvalidate(s);
		FSEventStreamRelease(s);
		return NULL;
	}
	return s;
}
*/
import "C"

import (
	"runtime/cgo"
	"unsafe"
)

// Follow reports the files and folders under dir that change, from now on,
// in batches at most every latency seconds (FSEvents coalesces them). ok is
// false if FSEvents can't follow dir. The stream runs until the process
// ends.
func Follow(dir string, latency float64) (changes <-chan []string, ok bool) {
	ch := make(chan []string, 16)
	h := cgo.NewHandle(ch)
	p := C.CString(dir)
	defer C.free(unsafe.Pointer(p))
	if C.follow(C.uintptr_t(h), p, C.double(latency)) == nil {
		h.Delete()
		return nil, false
	}
	return ch, true
}

//export goChanged
func goChanged(h C.uintptr_t, n C.size_t, paths **C.char) {
	list := unsafe.Slice(paths, int(n))
	batch := make([]string, len(list))
	for i, p := range list {
		batch[i] = C.GoString(p)
	}
	cgo.Handle(h).Value().(chan []string) <- batch // FSEvents waits, and keeps collecting, while we're busy
}
