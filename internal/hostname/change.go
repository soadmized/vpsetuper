package hostname

import (
	"context"
	"encoding/json"
	"os"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/soadmized/vpsetuper/internal/account"
	"github.com/soadmized/vpsetuper/internal/command"
	"github.com/soadmized/vpsetuper/internal/fileutil"
	"github.com/soadmized/vpsetuper/internal/host"
)

const hostnameJournal = host.StateDirectory + "/hostname-change.json"

type hostnamePlan struct {
	Target          string `json:"target"`
	PreviousStatic  string `json:"previousStatic"`
	PreviousCurrent string `json:"previousCurrent"`
}

type Change struct {
	plan            hostnamePlan
	journal         fileutil.Snapshot
	static, current string
	file            fileutil.Snapshot
	hosts           fileutil.Snapshot
	mappings        hostsUpdate
	cloud           fileutil.Snapshot
	cloudData       []byte
}

func Prepare(ctx context.Context, run command.Runner, target string) (Change, error) {
	cloudActive, err := cloudInitActive(ctx, run)
	if err != nil {
		return Change{}, err
	}

	hostnameFile, err := fileutil.Read("/etc/hostname", 0)
	if err != nil {
		return Change{}, errors.Wrap(err, "read static hostname configuration")
	}

	current, err := os.Hostname()
	if err != nil {
		return Change{}, errors.Wrap(err, "read current hostname")
	}

	hosts, err := fileutil.Read("/etc/hosts", 0)
	if err != nil {
		return Change{}, errors.Wrap(err, "read local host mappings")
	}

	static := strings.TrimSpace(hostnameFile.Text())

	journal, plan, err := readHostnamePlan(hostnameJournal, hostnamePlan{
		Target: target, PreviousStatic: static, PreviousCurrent: current,
	})
	if err != nil {
		return Change{}, err
	}

	mappings, err := updateHosts(hosts.Text(), plan.PreviousStatic, plan.PreviousCurrent, target)
	if err != nil {
		return Change{}, err
	}

	var (
		cloud     fileutil.Snapshot
		cloudData []byte
	)

	if cloudActive {
		cloud, cloudData, err = cloudHostname(ctx, run, target, mappings.final)
		if err != nil {
			return Change{}, err
		}
	}

	return Change{
		plan: plan, journal: journal, static: static, current: current, file: hostnameFile,
		hosts: hosts, mappings: mappings, cloud: cloud, cloudData: cloudData,
	}, nil
}

func (change *Change) Apply(ctx context.Context, run command.Runner) error {
	if change.needsSwitch() {
		err := fileutil.RootDirectory(host.StateDirectory, 0700)
		if err != nil {
			return errors.Wrap(err, "prepare hostname state directory")
		}
	}

	return change.apply(ctx, run, verifyHostname)
}

func readHostnamePlan(path string, initial hostnamePlan) (fileutil.Snapshot, hostnamePlan, error) {
	record, err := fileutil.Read(path, account.EffectiveUID())
	if err != nil || !record.Exists() {
		return record, initial, errors.Wrap(err, "read pending hostname change")
	}

	var plan hostnamePlan

	err = json.Unmarshal([]byte(record.Text()), &plan)
	if err != nil {
		return record, plan, errors.Wrap(err, "decode pending hostname change")
	}

	if plan.Target != initial.Target {
		return record, plan, errors.Errorf("finish the pending hostname change to %q before setting %q", plan.Target, initial.Target)
	}

	return record, plan, nil
}

func (change *Change) needsSwitch() bool {
	return change.static != change.plan.Target || change.current != change.plan.Target
}

func (change *Change) apply(ctx context.Context, run command.Runner, verify func(string) error) error {
	err := ctx.Err()
	if err != nil {
		return errors.Wrap(err, "apply hostname change")
	}

	if change.needsSwitch() {
		err = change.switchHostname(ctx, run)
		if err != nil {
			return err
		}
	}

	err = verify(change.plan.Target)
	if err != nil {
		return err
	}

	return change.complete()
}

func (change *Change) switchHostname(ctx context.Context, run command.Runner) error {
	target := change.plan.Target
	if change.static != target {
		err := change.file.Backup()
		if err != nil {
			return errors.Wrap(err, "backup the original hostname configuration")
		}
	}

	err := change.stageFiles()
	if err != nil {
		return err
	}

	_, err = run(ctx, command.Spec{Name: "hostnamectl", Args: []string{"--static", "--transient", "set-hostname", target}})

	return errors.Wrap(err, "set system hostname")
}

func (change *Change) stageFiles() error {
	data, err := json.Marshal(change.plan)
	if err != nil {
		return errors.Wrap(err, "encode pending hostname change")
	}

	err = change.journal.Write(append(data, '\n'), 0600, false, nil)
	if err != nil {
		return errors.Wrap(err, "record pending hostname change")
	}

	// Either hostname may be active if hostnamectl stops partway through.
	err = change.hosts.Write([]byte(change.mappings.staged), 0644, true, nil)
	if err != nil {
		return errors.Wrap(err, "add target hostname to /etc/hosts")
	}

	hosts, err := fileutil.Read(change.hosts.Path(), account.EffectiveUID())
	if err != nil {
		return errors.Wrap(err, "read staged /etc/hosts")
	}

	if hosts.Text() != change.mappings.staged {
		return errors.New("/etc/hosts changed during hostname setup")
	}

	change.hosts = hosts

	return nil
}

func (change *Change) complete() error {
	if change.cloud.Path() != "" {
		err := change.cloud.Write(change.cloudData, 0644, true, nil)
		if err != nil {
			return errors.Wrap(err, "update cloud-init hostname settings")
		}
	}

	err := change.hosts.Write([]byte(change.mappings.final), 0644, true, nil)
	if err != nil {
		return errors.Wrap(err, "update /etc/hosts")
	}

	journal, _, err := readHostnamePlan(change.journal.Path(), change.plan)
	if err != nil {
		return err
	}

	return errors.Wrap(journal.Remove(), "clear pending hostname change")
}

func verifyHostname(target string) error {
	current, err := os.Hostname()
	if err != nil {
		return errors.Wrap(err, "read configured hostname")
	}

	host, err := fileutil.Read("/etc/hostname", 0)
	if err != nil {
		return errors.Wrap(err, "verify static hostname configuration")
	}

	if current != target || strings.TrimSpace(host.Text()) != target {
		return errors.Errorf("hostname verification failed (running %q, static %q)", current, strings.TrimSpace(host.Text()))
	}

	return nil
}
