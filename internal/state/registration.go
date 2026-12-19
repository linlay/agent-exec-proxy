package state

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/linlay/agent-exec-proxy/internal/jsonutil"
)

// Registration persists the Link registration request ID before the first
// handshake so an interrupted handshake never creates a duplicate device.
type Registration struct {
	RequestID string `json:"requestId"`
	DeviceID  string `json:"deviceId,omitempty"`
}

type RegistrationStore struct {
	stateDir string
}

func NewRegistrationStore(stateDir string) *RegistrationStore {
	return &RegistrationStore{stateDir: stateDir}
}

func (s *RegistrationStore) FilePath(gatewayURL, subject string) string {
	scope := sha256.Sum256([]byte(gatewayURL + "\x00" + subject))
	return filepath.Join(s.stateDir, fmt.Sprintf("link-%x.json", scope))
}

func (s *RegistrationStore) LoadOrInit(gatewayURL, subject string) (Registration, error) {
	path := s.FilePath(gatewayURL, subject)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		r := Registration{RequestID: rand.Text()}
		return r, s.Save(gatewayURL, subject, r)
	}
	if err != nil {
		return Registration{}, err
	}
	var r Registration
	if err := jsonutil.StrictDecode(data, &r); err != nil || !jsonutil.ValidText(r.RequestID, 128) || (r.DeviceID != "" && !jsonutil.ValidDeviceID(r.DeviceID)) {
		return Registration{}, errors.New("invalid registration state")
	}
	return r, nil
}

func (s *RegistrationStore) Save(gatewayURL, subject string, r Registration) error {
	if !jsonutil.ValidText(r.RequestID, 128) || (r.DeviceID != "" && !jsonutil.ValidDeviceID(r.DeviceID)) {
		return errors.New("invalid registration payload")
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return WritePrivateFile(s.FilePath(gatewayURL, subject), data)
}
