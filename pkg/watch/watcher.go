package watch

import (
	"context"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/eko/monday/pkg/build"
	"github.com/eko/monday/pkg/config"
	"github.com/eko/monday/pkg/forward"
	"github.com/eko/monday/pkg/run"
	"github.com/eko/monday/pkg/setup"
	"github.com/eko/monday/pkg/write"
	radovskyb_watcher "github.com/radovskyb/watcher"
)

var (
	defaultExcludeDirectories = []string{".git", "node_modules", "vendor"}
)

type Watcher interface {
	Watch(ctx context.Context)
	Stop() error
}

// Watcher monitors health of the currently forwarded ports and launched applications.
type watcher struct {
	setuper      setup.Setuper
	builder      build.Builder
	writer       write.Writer
	runner       run.Runner
	forwarder    forward.Forwarder
	conf         *config.GlobalWatch
	project      *config.Project
	excludeDirs  []string
	mu           sync.Mutex
	fileWatchers map[string]*radovskyb_watcher.Watcher
}

// NewWatcher initializes a watcher instance monitoring services using both runner and forwarder
func NewWatcher(
	setuper setup.Setuper,
	builder build.Builder,
	writer write.Writer,
	runner run.Runner,
	forwarder forward.Forwarder,
	conf *config.GlobalWatch,
	project *config.Project,
) *watcher {
	excludeDirs := append([]string{}, defaultExcludeDirectories...)
	if conf != nil && len(conf.Exclude) > 0 {
		excludeDirs = append(excludeDirs, conf.Exclude...)
	}

	return &watcher{
		setuper:      setuper,
		builder:      builder,
		writer:       writer,
		runner:       runner,
		forwarder:    forwarder,
		conf:         conf,
		project:      project,
		excludeDirs:  excludeDirs,
		fileWatchers: make(map[string]*radovskyb_watcher.Watcher, 0),
	}
}

// Watch runs both local applications and forwarded ones and ensure they keep running.
// It also relaunch them in case of file changes.
func (w *watcher) Watch(ctx context.Context) {
	w.setuper.SetupAll()
	w.writer.WriteAll()
	w.builder.BuildAll()

	go w.runner.RunAll()
	go w.forwarder.ForwardAll(ctx)

	for _, application := range w.project.Applications {
		if !application.Watch {
			continue
		}

		go w.watchApplication(application)
	}
}

// Stop stops all currently active file watchers on local running applications
func (w *watcher) Stop() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	for _, fileWatcher := range w.fileWatchers {
		fileWatcher.Close()
	}

	return nil
}

func (w *watcher) watchApplication(application *config.Application) error {
	fileWatcher := radovskyb_watcher.New()
	fileWatcher.SetMaxEvents(1)
	fileWatcher.IgnoreHiddenFiles(true)
	fileWatcher.FilterOps(radovskyb_watcher.Write, radovskyb_watcher.Create, radovskyb_watcher.Remove)

	w.mu.Lock()
	w.fileWatchers[application.Name] = fileWatcher
	w.mu.Unlock()

	if err := fileWatcher.AddRecursive(application.GetPath()); err != nil {
		fmt.Printf("❌  Unable to watch directory of application '%s': %v\n", application.Name, err)
	}

	for _, directory := range w.excludeDirs {
		if _, err := os.Stat(directory); os.IsNotExist(err) {
			directory = fmt.Sprintf("%s/%s", application.GetPath(), directory)
		}

		fileWatcher.Ignore(directory)
	}

	go func() {
		_ = fileWatcher.Start(time.Millisecond * 100)
	}()

	done := make(chan bool)

	go func() {
		defer func() {
			if r := recover(); r != nil {
				fmt.Printf("❌  Recovered from a panic while watching application '%s': %v\n", application.Name, r)
			}
		}()

		for {
			select {
			case event := <-fileWatcher.Event:
				fmt.Printf("👓  Watcher has detected a file change: %v\n", event)
				w.builder.Build(application)
				w.runner.Restart(application)
			case err := <-fileWatcher.Error:
				fmt.Printf("❌  An error has occured while file watching: %v\n", err)
			}
		}
	}()

	<-done

	return nil
}
