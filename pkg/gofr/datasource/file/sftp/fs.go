package sftp

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/pkg/sftp"
	"gofr.dev/pkg/gofr/datasource/file"
	"golang.org/x/crypto/ssh"
)

const (
	statusSuccess = "SUCCESS"
	statusError   = "ERROR"
)

// errChDirNotSupported is returned by ChDir, which the SFTP client does not implement.
var errChDirNotSupported = errors.New("changing directory is not supported for SFTP")

// errSFTPClientNotConnected is returned by file operations when Connect failed or was never called.
var errSFTPClientNotConnected = errors.New("SFTP client is not connected; check the Connect error in the logs")

type FileSystem struct {
	logger  Logger
	metrics Metrics
	config  Config
	client  sftpClient
}

type Config struct {
	User            string
	Password        string
	Host            string
	Port            int
	HostKeyCallBack ssh.HostKeyCallback
}

func New(cfg Config) *FileSystem {
	return &FileSystem{config: cfg}
}

// UseLogger sets the logger for the FileSystem client.
func (f *FileSystem) UseLogger(logger any) {
	if l, ok := logger.(Logger); ok {
		f.logger = l
	}
}

// UseMetrics sets the metrics for the FileSystem client.
func (f *FileSystem) UseMetrics(metrics any) {
	if m, ok := metrics.(Metrics); ok {
		f.metrics = m
	}
}

// Connect establishes a connection to the SFTP server using the provided configuration.
func (f *FileSystem) Connect() {
	f.logger.Debugf("connecting to SFTP server with host `%v` and port `%v`", f.config.Host, f.config.Port)

	addr := fmt.Sprintf("%s:%d", f.config.Host, f.config.Port)

	config := &ssh.ClientConfig{
		User:            f.config.User,
		Auth:            []ssh.AuthMethod{ssh.Password(f.config.Password)},
		HostKeyCallback: f.config.HostKeyCallBack,
	}

	conn, err := ssh.Dial("tcp", addr, config)
	if err != nil {
		f.logger.Errorf("failed to connect with sftp with err %v", err)
		return
	}

	client, err := sftp.NewClient(conn)
	if err != nil {
		f.logger.Errorf("failed to create sftp client with err %v", err)
		return
	}

	f.client = client

	f.logger.Logf("connected to SFTP client successfully")
}

// connectedClient returns the SFTP client, or an error when Connect failed or was never called.
func (f *FileSystem) connectedClient() (sftpClient, error) {
	if f.client == nil {
		return nil, errSFTPClientNotConnected
	}

	return f.client, nil
}

func (f *FileSystem) Create(name string) (file.File, error) {
	status := statusError

	defer f.sendOperationStats(&FileLog{
		Operation: file.OpCreate,
		Location:  name,
		Status:    &status,
	}, time.Now())

	client, err := f.connectedClient()
	if err != nil {
		return nil, err
	}

	newFile, err := client.Create(name)
	if err != nil {
		return nil, err
	}

	status = statusSuccess

	return sftpFile{
		File:   newFile,
		logger: f.logger,
	}, nil
}

func (f *FileSystem) Mkdir(name string, _ os.FileMode) error {
	status := statusSuccess

	defer f.sendOperationStats(&FileLog{Operation: file.OpMkdir, Location: name, Status: &status}, time.Now())

	client, err := f.connectedClient()
	if err != nil {
		status = statusError
		return err
	}

	err = client.Mkdir(name)
	if err != nil {
		status = statusError
		return err
	}

	return nil
}

func (f *FileSystem) MkdirAll(path string, _ os.FileMode) error {
	status := statusSuccess

	defer f.sendOperationStats(&FileLog{Operation: file.OpMkdirAll, Location: path, Status: &status}, time.Now())

	client, err := f.connectedClient()
	if err != nil {
		status = statusError
		return err
	}

	err = client.MkdirAll(path)
	if err != nil {
		status = statusError
		return err
	}

	return nil
}

func (f *FileSystem) Open(name string) (file.File, error) {
	status := statusSuccess

	defer f.sendOperationStats(&FileLog{Operation: file.OpOpen, Location: name, Status: &status}, time.Now())

	client, err := f.connectedClient()
	if err != nil {
		status = statusError

		return nil, err
	}

	openedFile, err := client.Open(name)
	if err != nil {
		status = statusError

		return nil, err
	}

	return sftpFile{
		File:   openedFile,
		logger: f.logger,
	}, nil
}

func (f *FileSystem) OpenFile(name string, flag int, _ os.FileMode) (file.File, error) {
	status := statusSuccess

	defer f.sendOperationStats(&FileLog{Operation: file.OpOpenFile, Location: name, Status: &status}, time.Now())

	client, err := f.connectedClient()
	if err != nil {
		status = statusError

		return nil, err
	}

	openedFile, err := client.OpenFile(name, flag)
	if err != nil {
		status = statusError

		return nil, err
	}

	return sftpFile{
		File:   openedFile,
		logger: f.logger,
	}, nil
}

func (f *FileSystem) Remove(name string) error {
	status := statusSuccess

	defer f.sendOperationStats(&FileLog{Operation: file.OpRemove, Location: name, Status: &status}, time.Now())

	client, err := f.connectedClient()
	if err != nil {
		status = statusError
		return err
	}

	err = client.Remove(name)
	if err != nil {
		status = statusError
		return err
	}

	return nil
}

func (f *FileSystem) RemoveAll(path string) error {
	status := statusSuccess

	defer f.sendOperationStats(&FileLog{Operation: file.OpRemoveAll, Location: path, Status: &status}, time.Now())

	client, err := f.connectedClient()
	if err != nil {
		status = statusError
		return err
	}

	err = client.RemoveAll(path)
	if err != nil {
		status = statusError
		return err
	}

	return nil
}

func (f *FileSystem) Rename(oldname, newname string) error {
	status := statusSuccess

	defer f.sendOperationStats(&FileLog{Operation: file.OpRename, Location: fmt.Sprintf("%v to %v", oldname, newname),
		Status: &status}, time.Now())

	client, err := f.connectedClient()
	if err != nil {
		status = statusError
		return err
	}

	err = client.Rename(oldname, newname)
	if err != nil {
		status = statusError
		return err
	}

	return nil
}

func (f *FileSystem) ReadDir(dir string) ([]file.FileInfo, error) {
	status := statusSuccess

	defer f.sendOperationStats(&FileLog{Operation: file.OpReadDir, Location: dir, Status: &status}, time.Now())

	client, err := f.connectedClient()
	if err != nil {
		status = statusError
		return nil, err
	}

	dirs, err := client.ReadDir(dir)
	if err != nil {
		status = statusError
		return nil, err
	}

	newDirs := make([]file.FileInfo, 0, len(dirs))

	for _, v := range dirs {
		newDirs = append(newDirs, v)
	}

	return newDirs, nil
}

func (f *FileSystem) Stat(name string) (file.FileInfo, error) {
	status := statusSuccess

	defer f.sendOperationStats(&FileLog{Operation: file.OpStat, Location: name, Status: &status}, time.Now())

	client, err := f.connectedClient()
	if err != nil {
		status = statusError
		return nil, err
	}

	fileInfo, err := client.Stat(name)
	if err != nil {
		status = statusError
		return nil, err
	}

	return fileInfo, nil
}

func (f *FileSystem) ChDir(_ string) error {
	status := statusError

	defer f.sendOperationStats(&FileLog{Operation: file.OpChDir, Location: "", Status: &status}, time.Now())

	f.logger.Errorf("Chdir is not implemented for SFTP")

	return errChDirNotSupported
}

func (f *FileSystem) Getwd() (string, error) {
	status := statusSuccess

	defer f.sendOperationStats(&FileLog{Operation: file.OpGetwd, Location: "", Status: &status}, time.Now())

	client, err := f.connectedClient()
	if err != nil {
		status = statusError
		return "", err
	}

	name, err := client.Getwd()
	if err != nil {
		status = statusError
		return "", err
	}

	return name, nil
}

// TODO : Implement metrics.
func (f *FileSystem) sendOperationStats(fl *FileLog, startTime time.Time) {
	duration := time.Since(startTime).Microseconds()

	fl.Duration = duration

	f.logger.Debug(fl)
}
