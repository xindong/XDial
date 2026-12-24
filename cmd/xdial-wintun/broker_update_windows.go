package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"time"

	"github.com/tailscale/go-winio"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const brokerUpdatePrefix = "XDIAL-UPDATE-V2\n"

type brokerUpdateRequest struct {
	Args []string `json:"args"`
}

func brokerUpdateFrame(req brokerUpdateRequest) ([]byte, error) {
	body, err := json.Marshal(req)
	if err != nil || len(body) > 60000 {
		return nil, errors.New("invalid update request")
	}
	return append([]byte(brokerUpdatePrefix), body...), nil
}

func parseBrokerUpdateFrame(body []byte) (brokerUpdateRequest, bool) {
	if !strings.HasPrefix(string(body), brokerUpdatePrefix) {
		return brokerUpdateRequest{}, false
	}
	var req brokerUpdateRequest
	if json.Unmarshal(body[len(brokerUpdatePrefix):], &req) != nil {
		return brokerUpdateRequest{}, true
	}
	return req, true
}

func requestBrokerUpdate(path string, rel updateRelease) error {
	args := []string{rel.version.name, strconv.Itoa(rel.version.build), rel.revision, strconv.FormatInt(rel.size, 10), rel.sha256}
	if rel.version.display != "" {
		args = append(args, rel.version.display)
	}
	body, err := brokerUpdateFrame(brokerUpdateRequest{Args: args})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	c, err := winio.DialPipeAccess(ctx, updatePipe(), windows.GENERIC_READ|windows.FILE_WRITE_DATA)
	if err != nil {
		return errLease
	}
	defer c.Close()
	if pid := pipePID(c, true); pid == 0 || pid != brokerPID() {
		return errLease
	}
	if err := sendFrame(c, body); err != nil {
		return err
	}
	if c.SetDeadline(time.Now().Add(90*time.Second)) != nil {
		return errLease
	}
	ready, err := nextFrame(c, 1)
	if err != nil || len(ready) != 1 || ready[0] != 2 {
		return errLease
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	if _, err = io.CopyN(c, file, rel.size); err != nil {
		return err
	}
	ack, err := nextFrame(c, 1)
	if err != nil || len(ack) != 1 || ack[0] != 1 {
		return errLease
	}
	return nil
}

func waitBrokerUpdate(image string, rel updateRelease) error {
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		k, err := registry.OpenKey(registry.LOCAL_MACHINE, updateResultKey, registry.QUERY_VALUE|registry.WOW64_64KEY)
		if err == nil {
			state, _, _ := k.GetStringValue("UpdateResult")
			k.Close()
			switch state {
			case "success":
				if matchesInstallation(readInstallFacts(filepath.Dir(image)), rel.version, rel.revision) && brokerPID() != 0 {
					return nil
				}
			case "unchanged":
				return errors.New(tr("更新未完成，原版本未改动。请稍后重试。", "Update failed before replacement. Try again later."))
			case "restored":
				return errors.New(tr("更新失败，原版本已恢复。请重新打开 XDial。", "Update failed. The old version was restored. Reopen XDial."))
			case "broken":
				return errors.New(tr("更新失败，未能恢复原服务。请使用完整安装包修复。", "Service recovery failed. Repair with the full installer."))
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return errors.New(tr("更新等待超时，结果尚未确认。请先检查版本和服务状态，避免重复安装。", "Update timed out. Check the installed version and service before retrying."))
}

func updatePipe() string { return brokerPipe() + "-update" }

func (s adapterService) serveUpdate(ctx context.Context, c net.Conn) {
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	sid, err := processIdentity(pipePID(c, false), false, true)
	if err != nil || sid != s.sid || c.SetReadDeadline(time.Now().Add(90*time.Second)) != nil {
		return
	}
	body, err := nextFrame(c, 65535)
	if err != nil {
		return
	}
	req, ok := parseBrokerUpdateFrame(body)
	if !ok || stageBrokerUpdate(ctx, c, req) != nil {
		return
	}
	_ = sendFrame(c, []byte{1})
}
