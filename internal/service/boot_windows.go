package service

import (
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc/mgr"
)

// windowsOn reads the registry, because only administrators may ask the service manager.
func windowsOn() (bool, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\`+name, registry.QUERY_VALUE)
	if err != nil {
		return false, err
	}
	defer k.Close()
	start, _, err := k.GetIntegerValue("Start")
	return start == mgr.StartAutomatic, err
}

func windowsSet(on bool) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(name)
	if err != nil {
		return err
	}
	defer s.Close()
	c, err := s.Config()
	if err != nil {
		return err
	}
	c.StartType = mgr.StartManual
	if on {
		c.StartType = mgr.StartAutomatic
	}
	return s.UpdateConfig(c)
}
