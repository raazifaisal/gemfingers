package checkpoint

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"gemfingers/internal/rootfs"
)

// "git gc" writes all objects into a new pack and deletes the old files. So most
// of what a gone folder holds is not lost at all: the project has it in another
// file. The code here tells the two apart. In doubt an object counts as lost.

// objectSet knows which objects some folders of the store have.
type objectSet struct {
	files map[string]int64    // The object files, with their sizes.
	packs map[string][][]byte // The IDs in the packs, by object folder. A submodule has its own.
}

func (o *objectSet) add(store *os.Root, dir string, files map[string]int64) {
	for name, size := range files {
		if _, have := o.files[name]; !have {
			o.files[name] = size
		}
		base, isIndex := strings.CutSuffix(name, ".idx")
		if _, whole := files[base+".pack"]; !isIndex || !whole {
			continue
		}
		if ids, err := packIDs(store, dir+"/"+name); err == nil {
			folder := path.Dir(path.Dir(name))
			o.packs[folder] = append(o.packs[folder], ids)
		}
	}
}

func (o *objectSet) has(folder string, id []byte) bool {
	for _, ids := range o.packs[folder] {
		at := sort.Search(len(ids)/len(id), func(i int) bool { return bytes.Compare(ids[i*len(id):][:len(id)], id) >= 0 }) * len(id)
		if at < len(ids) && bytes.Equal(ids[at:at+len(id)], id) {
			return true
		}
	}
	name := hex.EncodeToString(id)
	_, loose := o.files[folder+"/"+name[:2]+"/"+name[2:]]
	return loose
}

// packIDs reads the sorted object IDs from the index of a pack (version 2 with
// SHA-1, see "git help format-pack"). It refuses all others.
func packIDs(store *os.Root, name string) ([]byte, error) {
	const ids, idSize, others = 8 + 256*4, 20, 4 + 4 // Others: a checksum and a place for each object.
	raw, err := rootfs.ReadFile(store, name, maxGitText)
	if err != nil {
		return nil, err
	}
	if len(raw) < ids || string(raw[:8]) != "\xfftOc\x00\x00\x00\x02" {
		return nil, errors.New("not an index of version 2")
	}
	count := int(binary.BigEndian.Uint32(raw[ids-4:]))
	least := ids + count*(idSize+others) + 2*idSize
	if len(raw) < least || len(raw) > least+count*8 {
		return nil, errors.New("not an index with SHA-1")
	}
	return raw[ids : ids+count*idSize], nil
}

// spare finds the files of a gone folder that nobody needs: have has the same
// objects, or Git cannot read them. indexes has the names of all pack indexes.
func (o *objectSet) spare(store *os.Root, dir string, files map[string]int64, indexes map[string]bool) []string {
	known := map[string]bool{} // By pack.
	inPack := func(base string) bool {
		if _, here := files[base+".idx"]; !here {
			return !indexes[base+".idx"] // Without an index anywhere it is no pack.
		}
		ids, err := packIDs(store, dir+"/"+base+".idx")
		if err != nil {
			return false
		}
		for id := range slices.Chunk(ids, 20) {
			if !o.has(path.Dir(path.Dir(base)), id) {
				return false
			}
		}
		return true
	}
	var spare []string
	for name, size := range files {
		other, same := o.files[name]
		folder, isSpare := path.Dir(name), false
		switch {
		case same: // Another size means that one of the two is damaged.
			isSpare = size == other
		case path.Base(folder) == "pack":
			base := strings.TrimSuffix(name, path.Ext(name))
			if _, done := known[base]; !done {
				known[base] = inPack(base)
			}
			isSpare = known[base]
		default:
			id, err := hex.DecodeString(path.Base(folder) + path.Base(name))
			isSpare = err == nil && len(id) == 20 && o.has(path.Dir(folder), id)
		}
		if isSpare {
			spare = append(spare, name)
		}
	}
	return spare
}

// lostObjects returns those of the gone folders that hold an object which the
// project lost, and not only moved to another file. When the folders are larger
// than storeLimit together, it deletes the spare files, the oldest first.
func (s *Store) lostObjects(store *os.Root, dir string, gone []int) ([]int, error) {
	if len(gone) == 0 {
		return nil, nil
	}
	defer maps.DeleteFunc(s.lists, func(name string, _ listing) bool { return strings.Contains(name, "gone-") })
	files, indexes := map[int]map[string]int64{}, map[string]bool{}
	have := &objectSet{files: map[string]int64{}, packs: map[string][][]byte{}}
	current := s.objects(store, dir+"/objects", ".", true)
	have.add(store, dir+"/objects", current)
	addIndexes := func(names map[string]int64) {
		for name := range names {
			indexes[name] = indexes[name] || path.Ext(name) == ".idx"
		}
	}
	addIndexes(current)
	for _, id := range gone {
		files[id] = s.objects(store, goneDir(dir, id), ".", true)
		addIndexes(files[id])
	}
	total, lost := int64(0), []int(nil)
	for _, id := range slices.Backward(gone) {
		folder := goneDir(dir, id)
		for _, size := range files[id] {
			total += size
		}
		spare := have.spare(store, folder, files[id], indexes)
		if len(spare) < len(files[id]) {
			lost = append(lost, id)
		}
		if total > storeLimit {
			for _, name := range spare {
				if err := store.Remove(filepath.FromSlash(folder + "/" + name)); err != nil {
					return nil, err
				}
				total -= files[id][name]
				delete(files[id], name)
			}
		}
		have.add(store, folder, files[id])
	}
	return lost, nil
}
