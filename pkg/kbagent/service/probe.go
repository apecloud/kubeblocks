/*
Copyright (C) 2022-2026 ApeCloud Co., Ltd

This file is part of KubeBlocks project

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as published by
the Free Software Foundation, either version 3 of the License, or
(at your option) any later version.

This program is distributed in the hope that it will be useful
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program.  If not, see <http://www.gnu.org/licenses/>.
*/

package service

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/go-logr/logr"
	"github.com/pkg/errors"
	"golang.org/x/exp/maps"

	"github.com/apecloud/kubeblocks/pkg/kbagent/proto"
	"github.com/apecloud/kubeblocks/pkg/kbagent/util"
)

const (
	defaultProbePeriodSeconds  = 60
	failureReportPeriodSeconds = 15
)

var (
	defaultRetrySendEventInterval = 1 * time.Minute
	fileChangeWatchDebounce       = 200 * time.Millisecond
)

func newProbeService(logger logr.Logger, actionService *actionService, probes []proto.Probe) (*probeService, error) {
	sp := &probeService{
		logger:                 logger,
		actionService:          actionService,
		probes:                 make(map[string]*proto.Probe),
		runners:                make(map[string]*probeRunner),
		retrySendEventInterval: defaultRetrySendEventInterval,
	}
	for i, p := range probes {
		if _, ok := actionService.actions[p.Action]; !ok {
			return nil, fmt.Errorf("probe %s has no action defined", p.Action)
		}
		sp.probes[p.Action] = &probes[i]
	}
	logger.Info(fmt.Sprintf("create service %s", sp.Kind()), "probes", strings.Join(maps.Keys(sp.probes), ","))
	return sp, nil
}

type probeService struct {
	logger                 logr.Logger
	actionService          *actionService
	probes                 map[string]*proto.Probe
	runners                map[string]*probeRunner
	sendEventWithMessage   func(logger *logr.Logger, reason string, message string, sync bool) error
	retrySendEventInterval time.Duration
	wg                     sync.WaitGroup
}

var _ Service = &probeService{}

func (s *probeService) Kind() string {
	return proto.ServiceProbe.Kind
}

func (s *probeService) URI() string {
	return proto.ServiceProbe.URI
}

func (s *probeService) Start() error {
	return s.start(context.Background())
}

func (s *probeService) start(ctx context.Context) error {
	for name := range s.probes {
		runner := &probeRunner{
			logger:                 s.logger.WithValues("probe", name),
			actionService:          s.actionService,
			latestEvent:            make(chan proto.ProbeEvent, 1),
			sendEventWithMessage:   s.sendEventWithMessage,
			retrySendEventInterval: s.retrySendEventInterval,
		}
		s.wg.Add(1)
		go func(probe *proto.Probe) {
			defer s.wg.Done()
			runner.run(ctx, probe)
		}(s.probes[name])
		s.runners[name] = runner
	}
	return nil
}

func (s *probeService) HandleConn(context.Context, net.Conn) error {
	return nil
}

func (s *probeService) HandleRequest(context.Context, []byte) ([]byte, error) {
	return nil, errors.Wrapf(proto.ErrNotImplemented, "service %s does not support request handling", s.Kind())
}

type probeRunner struct {
	logger                 logr.Logger
	actionService          *actionService
	ticker                 *time.Ticker
	succeedCount           int64
	failedCount            int64
	latestOutput           []byte
	latestEvent            chan proto.ProbeEvent
	sendEventWithMessage   func(logger *logr.Logger, reason string, message string, sync bool) error
	retrySendEventInterval time.Duration
	wg                     sync.WaitGroup
}

type fileChangeWatch struct {
	path string
	dir  bool
}

func (r *probeRunner) run(ctx context.Context, config *proto.Probe) {
	defer r.wg.Wait()
	// Normalize a private copy before the probe and report loops read it.
	probe := *config
	if probe.PeriodSeconds <= 0 {
		probe.PeriodSeconds = defaultProbePeriodSeconds
	}
	if probe.ReportPeriodSeconds > 0 && probe.ReportPeriodSeconds < probe.PeriodSeconds {
		probe.ReportPeriodSeconds = probe.PeriodSeconds
	}
	r.logger.Info("probe started", "config", probe)

	if probe.InitialDelaySeconds > 0 {
		timer := time.NewTimer(time.Duration(probe.InitialDelaySeconds) * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}

	// launch the report loop first
	r.launchReportLoop(ctx, &probe)

	r.launchProbeLoop(ctx, &probe, r.launchFileChangeWatchLoop(ctx, &probe))
}

func (r *probeRunner) launchProbeLoop(ctx context.Context, probe *proto.Probe, forceProbe <-chan struct{}) {
	r.ticker = time.NewTicker(time.Duration(probe.PeriodSeconds) * time.Second)
	defer r.ticker.Stop()

	r.probeLoop(ctx, probe, forceProbe)
}

func (r *probeRunner) probeLoop(ctx context.Context, probe *proto.Probe, forceProbe <-chan struct{}) {
	once := func(forceReport bool) {
		output, err := r.actionService.handleRequest(ctx, &proto.ActionRequest{Action: probe.Action})
		if err == nil {
			r.succeedCount++
			r.failedCount = 0
		} else {
			r.succeedCount = 0
			r.failedCount++
		}

		r.report(probe, output, err, forceReport)

		if succeed, _ := r.succeed(probe); succeed && !reflect.DeepEqual(output, r.latestOutput) {
			r.latestOutput = output
		}
	}

	// initial run
	once(false)

	for {
		select {
		case <-ctx.Done():
			return
		case <-r.ticker.C:
			once(false)
		case <-forceProbe:
			once(true)
		}
	}
}

func (r *probeRunner) report(probe *proto.Probe, output []byte, err error, forceReport bool) {
	var latestEvent *proto.ProbeEvent

	succeed, thresholdPoint := r.succeed(probe)
	switch {
	case forceReport && err == nil:
		latestEvent = r.buildEvent(probe.Instance, probe.Action, 0, output, "")
	case forceReport && err != nil:
		latestEvent = r.buildEvent(probe.Instance, probe.Action, -1, r.latestOutput, err.Error())
	case succeed && thresholdPoint ||
		succeed && !thresholdPoint && !reflect.DeepEqual(output, r.latestOutput):
		latestEvent = r.buildEvent(probe.Instance, probe.Action, 0, output, "")
	}
	if r.fail(probe) && r.shouldReportFailure(probe) {
		latestEvent = r.buildEvent(probe.Instance, probe.Action, -1, r.latestOutput, err.Error())
	}

	if latestEvent != nil {
		select {
		case r.latestEvent <- *latestEvent:
		default:
			gather(r.latestEvent) // drain the channel
			r.latestEvent <- *latestEvent
		}
	}
}

func (r *probeRunner) succeed(probe *proto.Probe) (bool, bool) {
	if r.succeedCount > 0 {
		successThreshold := probe.SuccessThreshold
		if successThreshold <= 0 {
			successThreshold = 1
		}
		return r.succeedCount >= int64(successThreshold), r.succeedCount == int64(successThreshold)
	}
	return false, false
}

func (r *probeRunner) fail(probe *proto.Probe) bool {
	if r.failedCount > 0 {
		failureThreshold := probe.FailureThreshold
		if failureThreshold <= 0 {
			failureThreshold = 1
		}
		return r.failedCount >= int64(failureThreshold)
	}
	return false
}

// shouldReportFailure limits the reports of a continuously failing probe to one per failureReportPeriodSeconds.
func (r *probeRunner) shouldReportFailure(probe *proto.Probe) bool {
	interval := max(int64(failureReportPeriodSeconds/max(probe.PeriodSeconds, 1)), 1)
	return (r.failedCount-int64(max(probe.FailureThreshold, 1)))%interval == 0
}

func (r *probeRunner) launchFileChangeWatchLoop(ctx context.Context, probe *proto.Probe) <-chan struct{} {
	if len(probe.ReportOnFileChange) == 0 {
		return nil
	}

	forceProbe := make(chan struct{}, 1)
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		r.logger.Error(err, "failed to create file-change probe watcher")
		return forceProbe
	}

	watches := make([]fileChangeWatch, 0, len(probe.ReportOnFileChange))
	watched := map[string]struct{}{}
	for _, path := range probe.ReportOnFileChange {
		watch, watchDir, err := buildFileChangeWatch(path)
		if err != nil {
			r.logger.Info("file-change probe watch path skipped", "path", path, "error", err.Error())
			continue
		}
		if _, ok := watched[watchDir]; ok {
			watches = append(watches, watch)
			continue
		}
		if err = watcher.Add(watchDir); err != nil {
			r.logger.Error(err, "failed to watch file-change probe directory", "path", watchDir)
			continue
		}
		watched[watchDir] = struct{}{}
		watches = append(watches, watch)
	}
	if len(watches) == 0 {
		_ = watcher.Close()
		return forceProbe
	}

	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer watcher.Close()

		var (
			timer  *time.Timer
			timerC <-chan time.Time
		)
		defer func() {
			if timer != nil {
				timer.Stop()
			}
		}()
		resetTimer := func() {
			if timer == nil {
				timer = time.NewTimer(fileChangeWatchDebounce)
				timerC = timer.C
				return
			}
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(fileChangeWatchDebounce)
		}
		trigger := func() {
			select {
			case forceProbe <- struct{}{}:
			default:
			}
		}

		for {
			select {
			case <-ctx.Done():
				return
			case event, ok := <-watcher.Events:
				if !ok {
					return
				}
				if watchedFileChanged(event, watches) {
					resetTimer()
				}
			case err, ok := <-watcher.Errors:
				if !ok {
					return
				}
				r.logger.Error(err, "file-change probe watcher error")
				trigger()
			case <-timerC:
				timer = nil
				timerC = nil
				trigger()
			}
		}
	}()
	return forceProbe
}

func buildFileChangeWatch(path string) (fileChangeWatch, string, error) {
	watch := fileChangeWatch{path: filepath.Clean(path)}
	info, err := os.Stat(watch.path)
	if err != nil && !os.IsNotExist(err) {
		return watch, "", err
	}
	if err == nil && info.IsDir() {
		watch.dir = true
		return watch, watch.path, nil
	}
	watchDir := filepath.Dir(watch.path)
	info, err = os.Stat(watchDir)
	if err != nil {
		return watch, "", err
	}
	if !info.IsDir() {
		return watch, "", fmt.Errorf("watch parent path %q is not a directory", watchDir)
	}
	return watch, watchDir, nil
}

func watchedFileChanged(event fsnotify.Event, watches []fileChangeWatch) bool {
	name := filepath.Clean(event.Name)
	for _, watch := range watches {
		if watch.dir {
			if event.Op&(fsnotify.Create|fsnotify.Remove|fsnotify.Rename) == 0 {
				continue
			}
			if filepath.Dir(name) == watch.path {
				return true
			}
			continue
		}
		if event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) == 0 {
			continue
		}
		if name == watch.path {
			return true
		}
	}
	return false
}

func (r *probeRunner) buildEvent(instance, probe string, code int32, output []byte, message string) *proto.ProbeEvent {
	return &proto.ProbeEvent{
		Instance: instance,
		Probe:    probe,
		Code:     code,
		Output:   output,
		Message:  message,
	}
}

func (r *probeRunner) launchReportLoop(ctx context.Context, probe *proto.Probe) {
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		var reportChan <-chan time.Time
		if probe.ReportPeriodSeconds > 0 {
			ticker := time.NewTicker(time.Duration(probe.ReportPeriodSeconds) * time.Second)
			defer ticker.Stop()
			reportChan = ticker.C
		}

		retryTicker := time.NewTicker(r.retrySendEventInterval)
		defer retryTicker.Stop()

		var event proto.ProbeEvent
		var hasEvent bool

		output := func() string {
			prefixLen := min(len(event.Output), 32)
			return string(event.Output[:prefixLen])
		}

		log := func(err error, msg string, retry, periodically bool) {
			if err == nil {
				r.logger.Info(msg, "retry", retry, "periodically", periodically,
					"probe", probe.Action, "code", event.Code, "output", output(), "message", event.Message)
			} else {
				r.logger.Error(err, msg, "retry", retry, "periodically", periodically,
					"probe", probe.Action, "code", event.Code, "output", output(), "message", event.Message)
			}
		}

		trySend := func(retry, periodically bool) bool {
			if !hasEvent {
				return true
			}

			msg, err := marshalEventWithSizeLimit(&event, &event.Message, &event.Output)
			if err != nil {
				log(err, "failed to marshal the probe event", retry, periodically)
				return true
			}

			if r.sendEventWithMessage == nil {
				r.sendEventWithMessage = util.SendEventWithMessage
			}
			err = r.sendEventWithMessage(&r.logger, event.Probe, string(msg), true)
			if err == nil {
				log(nil, "succeed to send the probe event", retry, periodically)
			} else {
				log(err, "failed to send the probe event, will retry later", retry, periodically)
			}
			return err == nil
		}

		needsRetry := false
		for {
			select {
			case <-ctx.Done():
				return
			case latest := <-r.latestEvent:
				event = latest
				hasEvent = true
				needsRetry = !trySend(false, false)

			case <-reportChan:
				needsRetry = !trySend(false, true)

			case <-retryTicker.C:
				if needsRetry {
					needsRetry = !trySend(true, false)
				}
			}
		}
	}()
}
