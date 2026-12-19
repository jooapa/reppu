package modes

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

// previous lists the SHA-256 of every earlier version of each built-in
// mode file. chat, code, larp and story are no longer built in (they are
// kept outside Reppu); their entries stay in case they return. A file in the modes folder that still matches one of them was
// never edited, so Upgrade may replace it with the current version. A file
// the user changed never matches and is left alone.
var previous = map[string][]string{
	"chat.reppu.yaml": {"c72dbdda5d438baa266798fb33e67e8d11975b143c4a49cac6e2aee6b7229dc9",
		"9edf43c8cc7a80a05b202dd1d648872623c9cd08a6794271eb667c4ca44b8b7c"},
	"code.reppu.yaml": {"9c00f815d82394fc4953ed860ae5e63503c865f2f7686cedef1638e6dc462c46",
		"6bffd5209cd58b96beceecae54dc280236688c840dfd238769a48946cc79419f",
		"76dc01702708e2fdd609cfbc6d18bd48183e038dd282f8c67ab48f2be2525181"},
	"dialogue.reppu.yaml": {"6a6a26e96fe6bcf04ed0fa5b14c20968232290826ea40ade8635c6268c71dd9e",
		"796143927d25d8607e9588a11f2526f8eb89ed6fa97418a9729105a42abdd792"},
	"larp.reppu.yaml": {"258c2ff31cb60f74220490021245682239e413020b75b7ae80d33565d11137e5", "f68aa7e296e7ca70bdb64a6f9cfb226f2b81b4302f88f82e234063ab64e5c8e9"},
	"roleplay.reppu.yaml": {"33e79f8d0f0b5cb5f21dec268d0d8ca705474d0637f23d8670185ded2ba7199c",
		"f8b05f445186f28435daa24d1efac5ab6eed6b549e21ffd845e66611719e6d1f",
		"2f6c29830f27d80f05a695c3f1f958acb225932101f76a3301a8c032e9905ab5"},
	"story.reppu.yaml": {"2716f62d81d5f4f243bb750de2010e9502f3a5009bae74d8cb65f7548acbfccc",
		"28a888ac33840448d7b88ce6cb6f8d592f8ac6c26cedab16f8aca88d72800a70"},
	"vanilla.reppu.yaml": {"393c1a2a9140e389249f97c57ef4487ef1ca73b9331bafe46613570a6c3dfce5",
		"0da5842316ede92bf139c802f8de9cd4562b5246b205b75ab7fcd700795ff7e0",
		"e0fa55fffc0eae66695e3a38839562fd251647c6131d713f697520792bc0d8cf",
		"c2b33ece9f450e1701807dc7a75e58993dd66e798b9dd0702013c93a3e60bac3"},
}

// retired are built-in modes that were removed; an unedited copy is
// deleted, an edited one stays (and is skipped with a warning if it no
// longer loads).
var retired = []string{"dialogue.reppu.yaml"}

// renamed are built-in modes that got a new name: an unedited old file
// is replaced by the new one; an edited one stays as the user's own mode.
var renamed = map[string]string{"roleplay.reppu.yaml": "larp.reppu.yaml"}

// Upgrade replaces unedited built-in mode files in dir with their current
// version, renames and deletes unedited renamed and retired ones, and
// returns what it changed.
func Upgrade(dir string) (updated, removed []string, err error) {
	files := DefaultFiles()
	for _, from := range slices.Sorted(maps.Keys(renamed)) {
		to := renamed[from]
		if files[to] == nil {
			continue // the new name is not a built-in (any more)
		}
		if !unedited(filepath.Join(dir, from), from) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(dir, to)); errors.Is(err, fs.ErrNotExist) {
			if err := os.WriteFile(filepath.Join(dir, to), files[to], 0o600); err != nil {
				return updated, removed, err
			}
			updated = append(updated, from+" -> "+to)
		} else {
			removed = append(removed, from)
		}
		if err := os.Remove(filepath.Join(dir, from)); err != nil {
			return updated, removed, err
		}
	}
	for _, f := range retired {
		files[f] = nil
	}
	for _, file := range slices.Sorted(maps.Keys(files)) {
		path := filepath.Join(dir, file)
		fi, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted on purpose
		}
		if err != nil {
			return updated, removed, err
		}
		if !fi.Mode().IsRegular() {
			continue
		}
		old, err := os.ReadFile(path)
		if err != nil {
			return updated, removed, err
		}
		sum := sha256.Sum256(old)
		if !slices.Contains(previous[file], hex.EncodeToString(sum[:])) {
			continue
		}
		if files[file] == nil {
			if err := os.Remove(path); err != nil {
				return updated, removed, err
			}
			removed = append(removed, file)
			continue
		}
		if err := os.WriteFile(path, files[file], 0o600); err != nil {
			return updated, removed, err
		}
		updated = append(updated, file)
	}
	return updated, removed, nil
}

// unedited reports whether path is a regular file identical to an earlier
// built-in version of file.
func unedited(path, file string) bool {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	sum := sha256.Sum256(data)
	return slices.Contains(previous[file], hex.EncodeToString(sum[:]))
}
