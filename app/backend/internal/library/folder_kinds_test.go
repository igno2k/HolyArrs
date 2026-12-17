package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/HolyArrs/holyarrs/app/backend/internal/core/database"
	domain "github.com/HolyArrs/holyarrs/app/backend/internal/core/model"
)

func insertTestDownloader(t *testing.T, s *database.Store, d domain.Downloader) int64 {
	t.Helper()
	if d.Category == "" {
		d.Category = "holyarrs"
	}
	if d.AfterImport == "" {
		d.AfterImport = "leave"
	}
	if d.State == "" {
		d.State = "ok"
	}
	if d.Priority == 0 {
		d.Priority = 1
	}
	if d.Tags == nil {
		d.Tags = []string{}
	}
	if d.PathMap == nil {
		d.PathMap = []domain.PathMap{}
	}
	var id int64
	if err := s.Write(context.Background(), func(tx *sql.Tx) error {
		var err error
		id, err = database.Insert(tx, "downloaders", &d, domain.System)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func insertTestSource(t *testing.T, s *database.Store, src domain.Source) int64 {
	t.Helper()
	if src.Format == "" {
		src.Format = "torznab"
	}
	if src.State == "" {
		src.State = "enabled"
	}
	if src.Priority == 0 {
		src.Priority = 25
	}
	if src.Kinds == nil {
		src.Kinds = []string{}
	}
	if src.Categories == nil {
		src.Categories = map[string][]int{}
	}
	if src.Extra == nil {
		src.Extra = map[string]string{}
	}
	if src.Tags == nil {
		src.Tags = []string{}
	}
	if src.MultiLanguages == nil {
		src.MultiLanguages = []string{}
	}
	if src.NoLanguageLanguages == nil {
		src.NoLanguageLanguages = []string{}
	}
	var id int64
	if err := s.Write(context.Background(), func(tx *sql.Tx) error {
		var err error
		id, err = database.Insert(tx, "sources", &src, domain.System)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestLinkPathsForKindFiltersBySourceKinds verifies that a Library folder is
// only hardlink-checked against Downloaders whose Sources can feed that
// folder's kind, while keeping unknown-kind paths checked as the safe default.
func TestLinkPathsForKindFiltersBySourceKinds(t *testing.T) {
	ctx := context.Background()

	t.Run("music-only plugin downloader does not flag movie or show folders", func(t *testing.T) {
		s := open(t)
		root := t.TempDir()
		moviesLib := filepath.Join(root, "movies")
		showsLib := filepath.Join(root, "tv")
		musicLib := filepath.Join(root, "music")
		usenetIn := filepath.Join(root, "usenet")
		audioIn := filepath.Join(root, "gone", "audio", "in") // missing dir simulates another mount
		for _, p := range []string{moviesLib, showsLib, musicLib, usenetIn} {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}

		insertTestDownloader(t, s, domain.Downloader{
			Name: "SABnzbd", Adapter: "sabnzbd", Protocol: "usenet", URL: "http://sab:8080",
			CategoryMovies: "movies", CategoryShows: "tv", Writable: true,
			PathMap: []domain.PathMap{{Theirs: "/downloads/usenet", Ours: usenetIn}},
		})
		insertTestDownloader(t, s, domain.Downloader{
			Name: "Soulseek", Adapter: "plugin", Protocol: "soulseek", URL: "plugin://slskd",
			PathMap: []domain.PathMap{{Theirs: "/downloads/audio", Ours: audioIn}},
		})
		insertTestSource(t, s, domain.Source{
			Name: "NZB", Protocol: "usenet", Format: "newznab", URL: "https://nzb.example",
			Kinds: []string{"movie", "tv"},
		})
		insertTestSource(t, s, domain.Source{
			Name: "Soulseek", Protocol: "soulseek", Format: "torznab", URL: "plugin://slskd",
			Kinds: []string{"music"},
		})

		// DownloadPathsForKind lists only the paths that can feed each kind.
		moviePaths, err := DownloadPathsForKind(ctx, s.Read(), "movie")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(moviePaths, []string{usenetIn}) {
			t.Fatalf("movie paths %v, want [%s]", moviePaths, usenetIn)
		}
		musicPaths, err := DownloadPathsForKind(ctx, s.Read(), "music")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(musicPaths, []string{audioIn}) {
			t.Fatalf("music paths %v, want [%s]", musicPaths, audioIn)
		}

		// Even when callers pass the full DownloadPaths list (as HTTP routes do),
		// AddFolder and RecheckFolder filter by the folder's kind.
		all, err := DownloadPaths(ctx, s.Read())
		if err != nil {
			t.Fatal(err)
		}
		mf, err := AddFolder(ctx, s, FolderInput{Path: moviesLib, Kind: "movie", Label: "Movies"}, all, domain.System)
		if err != nil {
			t.Fatal(err)
		}
		if mf.Health != "ok" {
			t.Fatalf("movie folder health %q (%s), want ok", mf.Health, mf.HealthReason)
		}
		sf, err := AddFolder(ctx, s, FolderInput{Path: showsLib, Kind: "show", Label: "Shows"}, all, domain.System)
		if err != nil {
			t.Fatal(err)
		}
		if sf.Health != "ok" {
			t.Fatalf("show folder health %q (%s), want ok", sf.Health, sf.HealthReason)
		}
		af, err := AddFolder(ctx, s, FolderInput{Path: musicLib, Kind: "music", Label: "Music"}, all, domain.System)
		if err != nil {
			t.Fatal(err)
		}
		if af.Health != "no_hardlink" {
			t.Fatalf("music folder health %q (%s), want no_hardlink", af.Health, af.HealthReason)
		}

		// RecheckFolder keeps the same kind-scoped verdict.
		got, _, err := RecheckFolder(ctx, s, mf.ID, all, domain.System, false)
		if err != nil {
			t.Fatal(err)
		}
		if got.Health != "ok" {
			t.Fatalf("rechecked movie folder %q (%s), want ok", got.Health, got.HealthReason)
		}
	})

	t.Run("movie downloader that cannot hardlink still flags movie folder", func(t *testing.T) {
		s := open(t)
		root := t.TempDir()
		moviesLib := filepath.Join(root, "movies")
		musicLib := filepath.Join(root, "music")
		movieIn := filepath.Join(root, "gone", "movies", "in")
		musicIn := filepath.Join(root, "music-in")
		for _, p := range []string{moviesLib, musicLib, musicIn} {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}

		insertTestDownloader(t, s, domain.Downloader{
			Name: "qBit", Adapter: "qbittorrent", Protocol: "torrent", URL: "http://qbit:8080",
			PathMap: []domain.PathMap{{Theirs: "/dl/movies", Ours: movieIn}},
		})
		insertTestDownloader(t, s, domain.Downloader{
			Name: "Soulseek", Adapter: "plugin", Protocol: "soulseek", URL: "plugin://slskd",
			PathMap: []domain.PathMap{{Theirs: "/dl/music", Ours: musicIn}},
		})
		insertTestSource(t, s, domain.Source{
			Name: "MoviesTracker", Protocol: "torrent", Format: "torznab", URL: "https://movies.example",
			Kinds: []string{"movie"},
		})
		insertTestSource(t, s, domain.Source{
			Name: "Soulseek", Protocol: "soulseek", Format: "torznab", URL: "plugin://slskd",
			Kinds: []string{"music"},
		})

		all, err := DownloadPaths(ctx, s.Read())
		if err != nil {
			t.Fatal(err)
		}
		mf, err := AddFolder(ctx, s, FolderInput{Path: moviesLib, Kind: "movie", Label: "Movies"}, all, domain.System)
		if err != nil {
			t.Fatal(err)
		}
		if mf.Health != "no_hardlink" {
			t.Fatalf("movie folder health %q (%s), want no_hardlink", mf.Health, mf.HealthReason)
		}
		af, err := AddFolder(ctx, s, FolderInput{Path: musicLib, Kind: "music", Label: "Music"}, all, domain.System)
		if err != nil {
			t.Fatal(err)
		}
		if af.Health != "ok" {
			t.Fatalf("music folder health %q (%s), want ok", af.Health, af.HealthReason)
		}
	})

	t.Run("paths of unknown kind are still checked", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			addSource func(t *testing.T, s *database.Store)
			extra     bool
			kind      string
		}{
			{
				name: "downloader with no source",
				kind: "movie",
			},
			{
				name: "source with empty kinds means all kinds",
				addSource: func(t *testing.T, s *database.Store) {
					insertTestSource(t, s, domain.Source{
						Name: "Any", Protocol: "torrent", Format: "torznab", URL: "https://any.example",
						Kinds: []string{},
					})
				},
				kind: "movie",
			},
			{
				name:  "extra save path not mapped to any downloader",
				extra: true,
				addSource: func(t *testing.T, s *database.Store) {
					insertTestSource(t, s, domain.Source{
						Name: "Soulseek", Protocol: "soulseek", Format: "torznab", URL: "plugin://slskd",
						Kinds: []string{"music"},
					})
				},
				kind: "movie",
			},
			{
				name: "empty folder kind falls back to checking all",
				addSource: func(t *testing.T, s *database.Store) {
					insertTestSource(t, s, domain.Source{
						Name: "MusicOnly", Protocol: "torrent", Format: "torznab", URL: "https://music.example",
						Kinds: []string{"music"},
					})
				},
				kind: "",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s := open(t)
				root := t.TempDir()
				lib := filepath.Join(root, "movies")
				gone := filepath.Join(root, "gone", "dl")
				if err := os.MkdirAll(lib, 0o755); err != nil {
					t.Fatal(err)
				}
				var extra []string
				if tc.extra {
					extra = []string{gone}
					insertTestDownloader(t, s, domain.Downloader{
						Name: "Soulseek", Adapter: "plugin", Protocol: "soulseek", URL: "plugin://slskd",
						PathMap: []domain.PathMap{{Theirs: "/dl/audio", Ours: filepath.Join(root, "gone", "audio")}},
					})
				} else {
					insertTestDownloader(t, s, domain.Downloader{
						Name: "qBit", Adapter: "qbittorrent", Protocol: "torrent", URL: "http://qbit:8080",
						PathMap: []domain.PathMap{{Theirs: "/dl", Ours: gone}},
					})
				}
				if tc.addSource != nil {
					tc.addSource(t, s)
				}
				all, err := DownloadPaths(ctx, s.Read(), extra...)
				if err != nil {
					t.Fatal(err)
				}
				got := CheckFolder(lib, LinkPathsForKind(ctx, s.Read(), tc.kind, lib, all, nil))
				if got.State != "no_hardlink" {
					t.Fatalf("state %q (%s), want no_hardlink", got.State, got.Reason)
				}
			})
		}
	})

	t.Run("shared path stays checked when a movie downloader also uses it", func(t *testing.T) {
		s := open(t)
		root := t.TempDir()
		lib := filepath.Join(root, "movies")
		shared := filepath.Join(root, "gone", "shared")
		if err := os.MkdirAll(lib, 0o755); err != nil {
			t.Fatal(err)
		}
		insertTestDownloader(t, s, domain.Downloader{
			Name: "Soulseek", Adapter: "plugin", Protocol: "soulseek", URL: "plugin://slskd",
			PathMap: []domain.PathMap{{Theirs: "/dl", Ours: shared}},
		})
		insertTestDownloader(t, s, domain.Downloader{
			Name: "qBit", Adapter: "qbittorrent", Protocol: "torrent", URL: "http://qbit:8080",
			PathMap: []domain.PathMap{{Theirs: "/dl", Ours: shared}},
		})
		insertTestSource(t, s, domain.Source{
			Name: "Soulseek", Protocol: "soulseek", Format: "torznab", URL: "plugin://slskd",
			Kinds: []string{"music"},
		})
		insertTestSource(t, s, domain.Source{
			Name: "Movies", Protocol: "torrent", Format: "torznab", URL: "https://movies.example",
			Kinds: []string{"movie"},
		})
		all, err := DownloadPaths(ctx, s.Read())
		if err != nil {
			t.Fatal(err)
		}
		got := CheckFolder(lib, LinkPathsForKind(ctx, s.Read(), "movie", lib, all, nil))
		if got.State != "no_hardlink" {
			t.Fatalf("shared path state %q (%s), want no_hardlink", got.State, got.Reason)
		}
	})

	t.Run("source downloader pin separates same-protocol downloaders by kind", func(t *testing.T) {
		s := open(t)
		root := t.TempDir()
		lib := filepath.Join(root, "movies")
		movieIn := filepath.Join(root, "dl-movies")
		musicIn := filepath.Join(root, "gone", "dl-music")
		for _, p := range []string{lib, movieIn} {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		movieDL := insertTestDownloader(t, s, domain.Downloader{
			Name: "qBit Movies", Adapter: "qbittorrent", Protocol: "torrent", URL: "http://qbit1:8080",
			PathMap: []domain.PathMap{{Theirs: "/dl/movies", Ours: movieIn}},
		})
		musicDL := insertTestDownloader(t, s, domain.Downloader{
			Name: "qBit Music", Adapter: "qbittorrent", Protocol: "torrent", URL: "http://qbit2:8080",
			PathMap: []domain.PathMap{{Theirs: "/dl/music", Ours: musicIn}},
		})
		insertTestSource(t, s, domain.Source{
			Name: "MovieTracker", Protocol: "torrent", Format: "torznab", URL: "https://movies.example",
			Kinds: []string{"movie"}, DownloaderID: &movieDL,
		})
		insertTestSource(t, s, domain.Source{
			Name: "MusicTracker", Protocol: "torrent", Format: "torznab", URL: "https://music.example",
			Kinds: []string{"music"}, DownloaderID: &musicDL,
		})
		all, err := DownloadPaths(ctx, s.Read())
		if err != nil {
			t.Fatal(err)
		}
		got := CheckFolder(lib, LinkPathsForKind(ctx, s.Read(), "movie", lib, all, nil))
		if got.State != "ok" {
			t.Fatalf("movie folder state %q (%s), want ok", got.State, got.Reason)
		}
	})

	t.Run("temporarily disabled music source still keeps its downloader music-only", func(t *testing.T) {
		s := open(t)
		root := t.TempDir()
		lib := filepath.Join(root, "movies")
		audioIn := filepath.Join(root, "gone", "audio")
		if err := os.MkdirAll(lib, 0o755); err != nil {
			t.Fatal(err)
		}
		insertTestDownloader(t, s, domain.Downloader{
			Name: "Soulseek", Adapter: "plugin", Protocol: "soulseek", URL: "plugin://slskd",
			PathMap: []domain.PathMap{{Theirs: "/dl/audio", Ours: audioIn}},
		})
		insertTestSource(t, s, domain.Source{
			Name: "Soulseek", Protocol: "soulseek", Format: "torznab", URL: "plugin://slskd",
			Kinds: []string{"music"}, State: "disabled",
		})
		all, err := DownloadPaths(ctx, s.Read())
		if err != nil {
			t.Fatal(err)
		}
		got := CheckFolder(lib, LinkPathsForKind(ctx, s.Read(), "movie", lib, all, nil))
		if got.State != "ok" {
			t.Fatalf("movie folder state %q (%s), want ok", got.State, got.Reason)
		}
	})
}

// TestCheckFoldersJobReprobesWhenSourceKindsChange verifies that narrowing a
// Source's kinds invalidates the timed quick-check cache and clears a former
// no_hardlink health on folders that Downloader no longer feeds.
func TestCheckFoldersJobReprobesWhenSourceKindsChange(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	root := t.TempDir()
	moviesLib := filepath.Join(root, "movies")
	audioIn := filepath.Join(root, "gone", "audio")
	if err := os.MkdirAll(moviesLib, 0o755); err != nil {
		t.Fatal(err)
	}
	insertTestDownloader(t, s, domain.Downloader{
		Name: "Soulseek", Adapter: "plugin", Protocol: "soulseek", URL: "plugin://slskd",
		PathMap: []domain.PathMap{{Theirs: "/dl/audio", Ours: audioIn}},
	})
	srcID := insertTestSource(t, s, domain.Source{
		Name: "Soulseek", Protocol: "soulseek", Format: "torznab", URL: "plugin://slskd",
		Kinds: []string{"movie", "tv", "music"},
	})
	lf, err := AddFolder(ctx, s, FolderInput{Path: moviesLib, Kind: "movie", Label: "Movies"}, []string{audioIn}, domain.System)
	if err != nil {
		t.Fatal(err)
	}
	_, q := folderCheckQueue(t, s, "")
	runFolderCheck(t, s, q, runNow)
	if got := storedFolder(t, s, lf.ID); got.Health != "no_hardlink" {
		t.Fatalf("initial health %q, want no_hardlink", got.Health)
	}

	raw, _ := json.Marshal([]string{"music"})
	if err := s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE sources SET kinds = ? WHERE id = ?", string(raw), srcID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	runFolderCheck(t, s, q, timedOnly)
	if got := storedFolder(t, s, lf.ID); got.Health != "ok" {
		t.Fatalf("after narrowing source kinds: health %q (%s), want ok", got.Health, got.HealthReason)
	}
}

// TestCheckFoldersJobReprobesWhenOnlyMusicPathsChange verifies that the timed
// quick-check cache key covers every kind's folder list: here only the music
// list changes (the movie and show lists stay empty), and a timed run must
// still re-probe and clear the stale no_hardlink health.
func TestCheckFoldersJobReprobesWhenOnlyMusicPathsChange(t *testing.T) {
	s := open(t)
	ctx := context.Background()
	root := t.TempDir()
	musicLib := filepath.Join(root, "music")
	audioIn := filepath.Join(root, "gone", "audio")
	if err := os.MkdirAll(musicLib, 0o755); err != nil {
		t.Fatal(err)
	}
	dlID := insertTestDownloader(t, s, domain.Downloader{
		Name: "Soulseek", Adapter: "plugin", Protocol: "soulseek", URL: "plugin://slskd",
		PathMap: []domain.PathMap{{Theirs: "/dl/audio", Ours: audioIn}},
	})
	insertTestSource(t, s, domain.Source{
		Name: "Soulseek", Protocol: "soulseek", Format: "torznab", URL: "plugin://slskd",
		Kinds: []string{"music"},
	})
	lf, err := AddFolder(ctx, s, FolderInput{Path: musicLib, Kind: "music", Label: "Music"}, []string{audioIn}, domain.System)
	if err != nil {
		t.Fatal(err)
	}
	_, q := folderCheckQueue(t, s, "")
	runFolderCheck(t, s, q, runNow)
	if got := storedFolder(t, s, lf.ID); got.Health != "no_hardlink" {
		t.Fatalf("initial health %q, want no_hardlink", got.Health)
	}

	if err := s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE downloaders SET state = 'disabled' WHERE id = ?", dlID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	runFolderCheck(t, s, q, timedOnly)
	if got := storedFolder(t, s, lf.ID); got.Health != "ok" {
		t.Fatalf("after the music list changed: health %q (%s), want ok", got.Health, got.HealthReason)
	}
}
