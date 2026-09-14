package archive

import (
	"archive/tar"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
	"go.podman.io/storage/pkg/idtools"
	"go.podman.io/storage/pkg/system"
	"golang.org/x/sys/unix"
)

// setupOverlayTestDir creates files in a directory with overlay whiteouts
// Tree layout
// .
// ├── d1     # opaque, 0700
// │   └── f1 # empty file, 0600
// ├── d2     # opaque, 0750
// │   └── f1 # empty file, 0660
// └── d3     # 0700
//
//	└── f1 # whiteout, 0000
func setupOverlayTestDir(t *testing.T, src string) {
	// Create opaque directory containing single file and permission 0700
	err := os.Mkdir(filepath.Join(src, "d1"), 0o700)
	require.NoError(t, err)

	err = system.Lsetxattr(filepath.Join(src, "d1"), getOverlayOpaqueXattrName(), []byte("y"), 0)
	require.NoError(t, err)

	err = os.WriteFile(filepath.Join(src, "d1", "f1"), []byte{}, 0o600)
	require.NoError(t, err)

	// Create another opaque directory containing single file but with permission 0750
	err = os.Mkdir(filepath.Join(src, "d2"), 0o750)
	require.NoError(t, err)

	err = system.Lsetxattr(filepath.Join(src, "d2"), getOverlayOpaqueXattrName(), []byte("y"), 0)
	require.NoError(t, err)

	err = os.WriteFile(filepath.Join(src, "d2", "f1"), []byte{}, 0o660)
	require.NoError(t, err)

	// Create regular directory with deleted file
	err = os.Mkdir(filepath.Join(src, "d3"), 0o700)
	require.NoError(t, err)

	err = system.Mknod(filepath.Join(src, "d3", "f1"), unix.S_IFCHR, 0)
	require.NoError(t, err)
}

func setupOverlayLowerDir(t *testing.T, lower string) {
	// Create a subdirectory to use as the "lower layer"'s copy of a deleted directory
	err := os.Mkdir(filepath.Join(lower, "d1"), 0o700)
	require.NoError(t, err)

	err = os.WriteFile(filepath.Join(lower, "d1", "f1"), []byte{}, 0o600)
	require.NoError(t, err)
}

func checkOpaqueness(t *testing.T, path string, opaque string) {
	xattrOpaque, err := system.Lgetxattr(path, getOverlayOpaqueXattrName())
	require.NoError(t, err)

	if string(xattrOpaque) != opaque {
		t.Fatalf("Unexpected opaque value: %q, expected %q", string(xattrOpaque), opaque)
	}
}

func checkOverlayWhiteout(t *testing.T, path string) {
	stat, err := os.Stat(path)
	require.NoError(t, err)

	statT, ok := stat.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("Unexpected type: %t, expected *syscall.Stat_t", stat.Sys())
	}
	if statT.Rdev != 0 {
		t.Fatalf("Non-zero device number for whiteout")
	}
}

func checkFileMode(t *testing.T, path string, perm os.FileMode) {
	stat, err := os.Stat(path)
	require.NoError(t, err)

	if stat.Mode() != perm {
		t.Fatalf("Unexpected file mode for %s: %o, expected %o", path, stat.Mode(), perm)
	}
}

func TestOverlayTarUntar(t *testing.T) {
	oldMask, err := system.Umask(0)
	require.NoError(t, err)
	defer func() {
		_, _ = system.Umask(oldMask) // Ignore err. This can only fail with ErrNotSupportedPlatform, in which case we would have failed above.
	}()

	src := t.TempDir()
	setupOverlayTestDir(t, src)

	lower := t.TempDir()
	setupOverlayLowerDir(t, lower)

	dst := t.TempDir()

	options := &TarOptions{
		Compression:    Uncompressed,
		WhiteoutFormat: OverlayWhiteoutFormat,
		WhiteoutData:   []string{lower},
	}
	archive, err := TarWithOptions(src, options)
	require.NoError(t, err)
	defer archive.Close()

	err = Untar(archive, dst, options)
	require.NoError(t, err)

	checkFileMode(t, filepath.Join(dst, "d1"), 0o700|os.ModeDir)
	checkFileMode(t, filepath.Join(dst, "d2"), 0o750|os.ModeDir)
	checkFileMode(t, filepath.Join(dst, "d3"), 0o700|os.ModeDir)
	checkFileMode(t, filepath.Join(dst, "d1", "f1"), 0o600)
	checkFileMode(t, filepath.Join(dst, "d2", "f1"), 0o660)
	checkFileMode(t, filepath.Join(dst, "d3", "f1"), os.ModeCharDevice|os.ModeDevice)

	checkOpaqueness(t, filepath.Join(dst, "d1"), "y")
	checkOpaqueness(t, filepath.Join(dst, "d2"), "")
	checkOpaqueness(t, filepath.Join(dst, "d3"), "")
	checkOverlayWhiteout(t, filepath.Join(dst, "d3", "f1"))
}

func TestOverlayTarAUFSUntar(t *testing.T) {
	oldMask, err := system.Umask(0)
	require.NoError(t, err)
	defer func() {
		_, _ = system.Umask(oldMask) // Ignore err. This can only fail with ErrNotSupportedPlatform, in which case we would have failed above.
	}()

	src := t.TempDir()
	setupOverlayTestDir(t, src)

	lower := t.TempDir()
	setupOverlayLowerDir(t, lower)

	dst := t.TempDir()

	archive, err := TarWithOptions(src, &TarOptions{
		Compression:    Uncompressed,
		WhiteoutFormat: OverlayWhiteoutFormat,
		WhiteoutData:   []string{lower},
	})
	require.NoError(t, err)
	defer archive.Close()

	err = Untar(archive, dst, &TarOptions{
		Compression:    Uncompressed,
		WhiteoutFormat: AUFSWhiteoutFormat,
	})
	require.NoError(t, err)

	checkFileMode(t, filepath.Join(dst, "d1"), 0o700|os.ModeDir)
	checkFileMode(t, filepath.Join(dst, "d1", WhiteoutOpaqueDir), 0o700)
	checkFileMode(t, filepath.Join(dst, "d2"), 0o750|os.ModeDir)
	checkFileMode(t, filepath.Join(dst, "d3"), 0o700|os.ModeDir)
	checkFileMode(t, filepath.Join(dst, "d1", "f1"), 0o600)
	checkFileMode(t, filepath.Join(dst, "d2", "f1"), 0o660)
	checkFileMode(t, filepath.Join(dst, "d3", WhiteoutPrefix+"f1"), 0)
}

func TestNestedOverlayWhiteouts(t *testing.T) {
	reader, writer := io.Pipe()

	go func() {
		tw := tar.NewWriter(writer)
		require.NoError(t, tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg,
			Name:     ".wh.foo",
			Size:     0,
			Uid:      os.Geteuid(),
			Gid:      os.Getegid(),
		}))
		require.NoError(t, tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg,
			Name:     "foo/.wh.bar",
			Size:     0,
			Uid:      os.Geteuid(),
			Gid:      os.Getegid(),
		}))
		require.NoError(t, tw.Close())
	}()

	dst := t.TempDir()

	err := Untar(reader, dst, &TarOptions{
		Compression:    Uncompressed,
		WhiteoutFormat: OverlayWhiteoutFormat,
	})
	require.NoError(t, err)
	checkFileMode(t, filepath.Join(dst, "foo"), os.ModeDevice|os.ModeCharDevice)
}

func TestOverlayTarWhiteoutIDMappings(t *testing.T) {
	for _, tc := range []struct {
		name    string
		owner   idtools.IDPair
		mapSize int
		chown   *idtools.IDPair
	}{
		{"root", idtools.IDPair{UID: 0, GID: 0}, 65535, nil},
		{"unmapped UID", idtools.IDPair{UID: 9, GID: 1}, 8, nil},
		{"unmapped GID", idtools.IDPair{UID: 1, GID: 9}, 8, nil},
		{"unmapped nonzero IDs", idtools.IDPair{UID: 9, GID: 10}, 8, nil},
		{"mapped IDs", idtools.IDPair{UID: 2, GID: 3}, 8, nil},
		{"forced owner", idtools.IDPair{UID: 0, GID: 0}, 65535, &idtools.IDPair{UID: 21, GID: 22}},
		{"forced owner with nonzero IDs", idtools.IDPair{UID: 9, GID: 10}, 8, &idtools.IDPair{UID: 21, GID: 22}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "removed")
			require.NoError(t, system.Mknod(path, unix.S_IFCHR, 0))
			require.NoError(t, os.Chown(path, tc.owner.UID, tc.owner.GID))

			idMaps := []idtools.IDMap{{ContainerID: 0, HostID: 1, Size: tc.mapSize}}
			reader, err := TarWithOptions(path, &TarOptions{
				WhiteoutFormat: OverlayWhiteoutFormat,
				UIDMaps:        idMaps,
				GIDMaps:        idMaps,
				ChownOpts:      tc.chown,
			})
			require.NoError(t, err)
			defer reader.Close()
			tr := tar.NewReader(reader)
			hdr, err := tr.Next()
			require.NoError(t, err)
			require.Equal(t, WhiteoutPrefix+"removed", hdr.Name)
			require.Equal(t, byte(tar.TypeReg), hdr.Typeflag)
			require.Zero(t, hdr.Size)
			require.Zero(t, hdr.Mode)
			owner := idtools.IDPair{}
			if tc.chown != nil {
				owner = *tc.chown
			}
			require.Equal(t, owner.UID, hdr.Uid)
			require.Equal(t, owner.GID, hdr.Gid)
			require.Empty(t, hdr.Uname)
			require.Empty(t, hdr.Gname)
			_, err = tr.Next()
			require.ErrorIs(t, err, io.EOF)
		})
	}
}

func TestOverlayTarFileAndDirectoryIDMappings(t *testing.T) {
	src, lower := t.TempDir(), t.TempDir()
	for _, name := range []string{"directory", "opaque"} {
		require.NoError(t, os.Mkdir(filepath.Join(src, name), 0o700))
		require.NoError(t, os.Mkdir(filepath.Join(lower, name), 0o700))
	}
	require.NoError(t, system.Lsetxattr(filepath.Join(src, "opaque"), getOverlayOpaqueXattrName(), []byte("y"), 0))
	require.NoError(t, os.WriteFile(filepath.Join(src, "file"), []byte("contents"), 0o600))

	for _, forceChown := range []bool{false, true} {
		t.Run(fmt.Sprintf("forceChown=%t", forceChown), func(t *testing.T) {
			opts := &TarOptions{
				WhiteoutFormat: OverlayWhiteoutFormat,
				WhiteoutData:   []string{lower},
				UIDMaps:        []idtools.IDMap{{ContainerID: 7, HostID: os.Getuid(), Size: 1}},
				GIDMaps:        []idtools.IDMap{{ContainerID: 11, HostID: os.Getgid(), Size: 1}},
			}
			owner := idtools.IDPair{UID: 7, GID: 11}
			if forceChown {
				owner = idtools.IDPair{UID: 21, GID: 22}
				opts.ChownOpts = &owner
			}
			reader, err := TarWithOptions(src, opts)
			require.NoError(t, err)
			defer reader.Close()
			tr := tar.NewReader(reader)
			names := []string{}
			for {
				hdr, err := tr.Next()
				if err == io.EOF {
					break
				}
				require.NoError(t, err)
				names = append(names, hdr.Name)
				require.Equal(t, owner.UID, hdr.Uid, hdr.Name)
				require.Equal(t, owner.GID, hdr.Gid, hdr.Name)
				if forceChown {
					require.Empty(t, hdr.Uname, hdr.Name)
					require.Empty(t, hdr.Gname, hdr.Name)
				}
			}
			require.ElementsMatch(t, []string{"directory/", "file", "opaque/", "opaque/" + WhiteoutOpaqueDir}, names)
		})
	}
}

func TestPrepareAddFileUnmappedIDs(t *testing.T) {
	for _, tc := range []struct {
		name        string
		directory   bool
		unmappedUID bool
	}{
		{"file UID", false, true},
		{"file GID", false, false},
		{"directory UID", true, true},
		{"directory GID", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "entry")
			if tc.directory {
				require.NoError(t, os.Mkdir(path, 0o700))
			} else {
				require.NoError(t, os.WriteFile(path, nil, 0o600))
			}
			uid, gid := os.Getuid(), os.Getgid()
			unmappedID := gid
			if tc.unmappedUID {
				unmappedID = uid
				uid++
			} else {
				gid++
			}
			for _, chown := range []*idtools.IDPair{nil, {UID: 21, GID: 22}} {
				ta := &tarWriter{
					IDMappings: idtools.NewIDMappingsFromMaps(
						[]idtools.IDMap{{ContainerID: 0, HostID: uid, Size: 1}},
						[]idtools.IDMap{{ContainerID: 0, HostID: gid, Size: 1}}),
					WhiteoutConverter: GetWhiteoutConverter(OverlayWhiteoutFormat, nil),
					ChownOpts:         chown,
				}
				_, err := ta.prepareAddFile(path, "entry")
				require.EqualError(t, err, fmt.Sprintf("host ID %d cannot be mapped to a container ID", unmappedID))
			}
		})
	}
}
