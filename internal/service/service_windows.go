//go:build windows

package service

import (
	"context"
	"fmt"
	"time"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

func Install(spec Spec) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect Windows Service Manager (run as Administrator): %w", err)
	}
	defer m.Disconnect()

	if existing, err := m.OpenService(WindowsServiceName); err == nil {
		_ = existing.Close()
		return fmt.Errorf("service %s is already installed", WindowsServiceName)
	}
	cfg := mgr.Config{
		DisplayName: WindowsDisplayName,
		Description: WindowsDescription,
		StartType:   mgr.StartAutomatic,
	}
	s, err := m.CreateService(WindowsServiceName, spec.BinaryPath, cfg, "serve", "-config", spec.ConfigPath)
	if err != nil {
		return fmt.Errorf("create Windows service: %w", err)
	}
	defer s.Close()
	return nil
}

func Uninstall(_ bool) error {
	m, err := mgr.Connect()
	if err != nil {
		return fmt.Errorf("connect Windows Service Manager: %w", err)
	}
	defer m.Disconnect()
	s, err := m.OpenService(WindowsServiceName)
	if err != nil {
		return nil
	}
	defer s.Close()
	_, _ = s.Control(svc.Stop)
	return s.Delete()
}

func Start(_ bool) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(WindowsServiceName)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.Start()
}

func Stop(_ bool) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(WindowsServiceName)
	if err != nil {
		return err
	}
	defer s.Close()
	_, err = s.Control(svc.Stop)
	return err
}

func Restart(systemScope bool) error {
	_ = Stop(systemScope)
	time.Sleep(time.Second)
	return Start(systemScope)
}

func Status(_ bool) (StatusInfo, error) {
	info := StatusInfo{Backend: "windows-scm", UnitPath: WindowsServiceName}
	m, err := mgr.Connect()
	if err != nil {
		info.Detail = "unable to query Service Control Manager"
		return info, nil
	}
	defer m.Disconnect()
	s, err := m.OpenService(WindowsServiceName)
	if err != nil {
		info.Detail = "not installed"
		return info, nil
	}
	defer s.Close()
	info.Installed = true
	st, err := s.Query()
	if err != nil {
		info.Detail = "unknown"
		return info, nil
	}
	info.Running = st.State == svc.Running
	switch st.State {
	case svc.Running:
		info.Detail = "running"
	case svc.Stopped:
		info.Detail = "stopped"
	case svc.StartPending:
		info.Detail = "starting"
	case svc.StopPending:
		info.Detail = "stopping"
	default:
		info.Detail = fmt.Sprintf("state=%d", st.State)
	}
	return info, nil
}

type scmHandler struct {
	run func(context.Context) error
}

func (h scmHandler) Execute(_ []string, r <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	const accepted = svc.AcceptStop | svc.AcceptShutdown
	changes <- svc.Status{State: svc.StartPending}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.run(ctx) }()

	changes <- svc.Status{State: svc.Running, Accepts: accepted}

	for {
		select {
		case err := <-done:
			changes <- svc.Status{State: svc.StopPending}
			if err != nil {
				return false, 1
			}
			return false, 0
		case req := <-r:
			switch req.Cmd {
			case svc.Interrogate:
				changes <- req.CurrentStatus
			case svc.Stop, svc.Shutdown:
				changes <- svc.Status{State: svc.StopPending}
				cancel()
				<-done
				return false, 0
			}
		}
	}
}

func runIfWindowsService(run func(context.Context) error) (bool, error) {
	isSvc, err := svc.IsWindowsService()
	if err != nil || !isSvc {
		return false, err
	}
	return true, svc.Run(WindowsServiceName, scmHandler{run: run})
}
