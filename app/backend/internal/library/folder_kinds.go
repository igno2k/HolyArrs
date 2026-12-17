package library

import (
	"context"
	"slices"

	"github.com/HolyArrs/holyarrs/app/backend/internal/core/database"
	domain "github.com/HolyArrs/holyarrs/app/backend/internal/core/model"
	"github.com/HolyArrs/holyarrs/app/backend/internal/mediafiles"
)

// DownloadPathsForKind lists the folders Downloaders that can feed Library
// folders of kind (movie, show or music) save into, plus extra (the save path
// set at start). When kind is empty or a Downloader has no Source feeding it
// yet, its paths stay as the safe default.
func DownloadPathsForKind(ctx context.Context, db database.Lister, kind string, extra ...string) ([]string, error) {
	all, err := database.Select[domain.Downloader](ctx, db, "downloaders", "removed = 0")
	if err != nil {
		return nil, err
	}
	var srcs []domain.Source
	srcKind, ok := sourceKindFor(kind)
	if ok {
		if s, serr := database.Select[domain.Source](ctx, db, "sources", "1=1"); serr == nil {
			srcs = s
		} else {
			ok = false
		}
	}
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, p := range extra {
		add(p)
	}
	for _, d := range all {
		if d.State == "disabled" {
			continue
		}
		if ok && !downloaderFeedsKind(d, srcKind, srcs, all) {
			continue
		}
		for _, m := range d.PathMap {
			add(m.Ours)
		}
	}
	return out, nil
}

// LinkPathsForKind keeps the download folders a Library folder of kind (movie,
// show or music) with these new-title tags needs hardlinks from. Only
// Downloaders whose Sources serve kind count; when kind is empty or no Source
// feeds a Downloader yet, it stays checked as the safe default. A path that
// only Downloaders the tag routing never picks for those titles save into is
// left out, so a Downloader on another disk does not mark the folder as
// copying. Then: when one Downloader saves into several folders (often one
// per kind of title, each on its own disk), the Library folder only needs
// hardlinks from one of them, so that Downloader's folders are left out once
// one of them links. Each import still links from the folder it really used,
// and copies when that fails, as Sonarr and Radarr do. A path map does not
// say which kind of title each folder holds, so a folder of the other kind
// that links is enough here too.
func LinkPathsForKind(ctx context.Context, db database.Lister, kind, path string, paths, tags []string) []string {
	if db == nil {
		return paths
	}
	all, err := database.Select[domain.Downloader](ctx, db, "downloaders", "removed = 0")
	if err != nil {
		return paths
	}
	var live []domain.Downloader
	for _, d := range all {
		if d.State != "disabled" {
			live = append(live, d)
		}
	}
	if srcKind, ok := sourceKindFor(kind); ok {
		if srcs, serr := database.Select[domain.Source](ctx, db, "sources", "1=1"); serr == nil {
			var match []domain.Downloader
			for _, d := range live {
				if downloaderFeedsKind(d, srcKind, srcs, all) {
					match = append(match, d)
				}
			}
			paths = dropExclusivePaths(paths, live, match)
			live = match
		}
	}
	picked := mediafiles.Downloaders(live, tags, func(d domain.Downloader) []string { return d.Tags })
	if len(picked) > 0 {
		paths = dropExclusivePaths(paths, live, picked)
		live = picked
	}
	in := map[string]bool{}
	for _, p := range paths {
		in[p] = true
	}
	// Usenet files are moved, not hardlinked (nothing seeds them), so a
	// folder only such Downloaders save into does not need hardlinks, as in
	// Sonarr and Radarr (#1906). A read-only one keeps its files, so its imports
	// still link and its folders still count.
	usenet, linked := map[string]bool{}, map[string]bool{}
	for _, d := range live {
		for _, m := range d.PathMap {
			if movesFiles(d) {
				usenet[m.Ours] = true
			} else {
				linked[m.Ours] = true
			}
		}
	}
	drop, alone := map[string]bool{}, map[string]bool{}
	for p := range usenet {
		if !linked[p] {
			drop[p] = true
		}
	}
	for _, d := range live {
		if movesFiles(d) {
			continue
		}
		var own []string
		for _, m := range d.PathMap {
			if in[m.Ours] {
				own = append(own, m.Ours)
			}
		}
		if len(own) < 2 {
			for _, p := range own {
				alone[p] = true
			}
			continue
		}
		for _, p := range own {
			if ok, _ := canLink(p, path); ok {
				for _, q := range own {
					drop[q] = true
				}
				break
			}
		}
	}
	var out []string
	for _, p := range paths {
		if !drop[p] || alone[p] && !usenet[p] {
			out = append(out, p)
		}
	}
	return out
}

// sourceKindFor maps a Library folder or title kind to the name Sources store
// in their kinds list.
func sourceKindFor(kind string) (string, bool) {
	switch kind {
	case "movie":
		return "movie", true
	case "show", "tv":
		return "tv", true
	case "music", "artist":
		return "music", true
	default:
		return "", false
	}
}

// sourceHandlesKind reports whether src searches for srcKind; an empty kinds
// list means every kind.
func sourceHandlesKind(src domain.Source, srcKind string) bool {
	return len(src.Kinds) == 0 || slices.Contains(src.Kinds, srcKind)
}

// sameDownloaderTarget reports whether grabs from src match d's protocol and,
// for a plugin's own download type, the same plugin address.
func sameDownloaderTarget(src domain.Source, d domain.Downloader) bool {
	if src.Protocol != d.Protocol {
		return false
	}
	if d.Protocol != "torrent" && d.Protocol != "usenet" {
		// A plugin's own download type only goes to that same plugin's Downloader.
		return d.Adapter == "plugin" && d.URL == src.URL
	}
	return true
}

// sourceFeedsDownloader reports whether grabs from src can be sent to d,
// respecting an active pin on src.DownloaderID.
func sourceFeedsDownloader(src domain.Source, d domain.Downloader, active []domain.Downloader) bool {
	if !sameDownloaderTarget(src, d) {
		return false
	}
	if src.DownloaderID != nil {
		// A pin to another active Downloader of the same protocol sends
		// grabs only there; a pin to a removed or wrong-protocol one falls
		// back to any Downloader of that protocol.
		for _, o := range active {
			if o.ID == *src.DownloaderID && sameDownloaderTarget(src, o) {
				return o.ID == d.ID
			}
		}
	}
	return true
}

// downloaderFeedsKind reports whether d can receive downloads of srcKind based
// on the Sources that feed it. Enabled and paused Sources decide first; if
// none feed d, disabled Sources are checked so temporarily pausing a Source
// does not flip a single-kind Downloader to unknown. With no matching Source
// at all, d's kinds are unknown and it stays checked.
func downloaderFeedsKind(d domain.Downloader, srcKind string, srcs []domain.Source, active []domain.Downloader) bool {
	var live, disabled []domain.Source
	for _, src := range srcs {
		if !sourceFeedsDownloader(src, d, active) {
			continue
		}
		if src.State == "disabled" {
			disabled = append(disabled, src)
		} else {
			live = append(live, src)
		}
	}
	feeding := live
	if len(feeding) == 0 {
		feeding = disabled
	}
	if len(feeding) == 0 {
		return true
	}
	for _, src := range feeding {
		if sourceHandlesKind(src, srcKind) {
			return true
		}
	}
	return false
}

// dropExclusivePaths drops paths mapped only to Downloaders in all that are
// absent from keep. Paths not owned by any Downloader in all stay.
func dropExclusivePaths(paths []string, all, keep []domain.Downloader) []string {
	kept, other := map[string]bool{}, map[string]bool{}
	for _, d := range keep {
		for _, m := range d.PathMap {
			kept[m.Ours] = true
		}
	}
	for _, d := range all {
		for _, m := range d.PathMap {
			if !kept[m.Ours] {
				other[m.Ours] = true
			}
		}
	}
	if len(other) == 0 {
		return paths
	}
	var out []string
	for _, p := range paths {
		if !other[p] {
			out = append(out, p)
		}
	}
	return out
}
