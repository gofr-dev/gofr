package sftp

import (
	"errors"
	"os"
	"testing"

	"github.com/pkg/sftp"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	File "gofr.dev/pkg/gofr/datasource/file"
)

type mocks struct {
	client  *MocksftpClient
	logger  *MockLogger
	metrics *MockMetrics
	file    *File.MockFile
}

var (
	errCreateFile = errors.New("failed to create file")
	errOpenFile   = errors.New("failed to open file")
)

func getMocks(t *testing.T) (FileSystem, mocks) {
	t.Helper()

	ctrl := gomock.NewController(t)

	mockClient := NewMocksftpClient(ctrl)
	mockLogger := NewMockLogger(ctrl)
	mockMetrics := NewMockMetrics(ctrl)
	mockFile := File.NewMockFile(ctrl)

	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes()

	client := FileSystem{logger: mockLogger, metrics: mockMetrics, client: mockClient}

	return client, mocks{
		client:  mockClient,
		logger:  mockLogger,
		metrics: mockMetrics,
		file:    mockFile,
	}
}

func TestFiles_Mkdir(t *testing.T) {
	files, mocks := getMocks(t)

	testCases := []struct {
		desc string
		err  error
	}{
		{"directory created successfully", nil},
		{"directory creation failed", errCreateFile},
	}

	for _, tc := range testCases {
		mocks.client.EXPECT().Mkdir("/test").Return(tc.err)

		err := files.Mkdir("/test", 1)

		require.Equal(t, tc.err, err, "TEST[%d] Failed. Desc %v")
	}
}

func TestFiles_MkdirAll(t *testing.T) {
	files, mocks := getMocks(t)

	testCases := []struct {
		desc string
		err  error
	}{
		{"directory created successfully", nil},
		{"directory creation failed", errCreateFile},
	}

	for _, tc := range testCases {
		mocks.client.EXPECT().MkdirAll("/test").Return(tc.err)

		err := files.MkdirAll("/test", 1)

		require.Equal(t, tc.err, err, "TEST[%d] Failed. Desc %v")
	}
}

func TestFiles_Remove(t *testing.T) {
	files, mocks := getMocks(t)

	testCases := []struct {
		desc string
		err  error
	}{
		{"directory removed successfully", nil},
		{"directory removal failed", errCreateFile},
	}

	for _, tc := range testCases {
		mocks.client.EXPECT().Remove("/test").Return(tc.err)

		err := files.Remove("/test")

		require.Equal(t, tc.err, err, "TEST[%d] Failed. Desc %v")
	}
}

func TestFiles_RemoveAll(t *testing.T) {
	files, mocks := getMocks(t)

	testCases := []struct {
		desc string
		err  error
	}{
		{"directory removed successfully", nil},
		{"directory removal failed", errCreateFile},
	}

	for _, tc := range testCases {
		mocks.client.EXPECT().RemoveAll("/test/upload").Return(tc.err)

		err := files.RemoveAll("/test/upload")

		require.Equal(t, tc.err, err, "TEST[%d] Failed. Desc %v")
	}
}

func TestFiles_Rename(t *testing.T) {
	files, mocks := getMocks(t)

	testCases := []struct {
		desc string
		err  error
	}{
		{"directory renamed successfully", nil},
		{"directory rename failed", errCreateFile},
	}

	for i, tc := range testCases {
		mocks.client.EXPECT().Rename("test.csv", "new_test.csv").Return(tc.err)

		err := files.Rename("test.csv", "new_test.csv")

		require.Equal(t, tc.err, err, "TEST[%d] Failed. Desc %v", i, tc.desc)
	}
}

func TestFiles_ChDir(t *testing.T) {
	files, mocks := getMocks(t)

	mocks.logger.EXPECT().Errorf("Chdir is not implemented for SFTP")

	err := files.ChDir("test.csv")

	require.ErrorIs(t, err, errChDirNotSupported, "TEST[%d] Failed. Desc %v")
}

func TestFiles_GetWd(t *testing.T) {
	files, mocks := getMocks(t)

	testCases := []struct {
		desc string
		name string
		err  error
	}{
		{"directory renamed successfully", "file", nil},
		{"directory rename failed", "", errCreateFile},
	}

	for i, tc := range testCases {
		mocks.client.EXPECT().Getwd().Return(tc.name, tc.err)

		name, err := files.Getwd()

		require.Equal(t, tc.name, name, "TEST[%d] Failed. Desc %v", i, tc.desc)
		require.Equal(t, tc.err, err, "Test[%d] Failed.\n DESC %v", i, tc.desc)
	}
}

func TestFiles_Create(t *testing.T) {
	client, mocks := getMocks(t)

	mockSftpFile := sftp.File{}

	testCases := []struct {
		desc     string
		name     string
		expFile  File.File
		expError error
	}{
		{"File Created Successfully", "text.csv", sftpFile{File: &mockSftpFile, logger: mocks.logger}, nil},
		{"File Creation Failed", "text.csv", nil, errCreateFile},
	}

	for i, tc := range testCases {
		mocks.client.EXPECT().Create(tc.name).Return(&mockSftpFile, tc.expError)

		createdFile, err := client.Create(tc.name)

		require.Equal(t, tc.expFile, createdFile, "Test[%d] Failed.\n DESC %v", i, tc.desc)
		require.Equal(t, tc.expError, err, "Test[%d] Failed.\n DESC %v", i, tc.desc)
	}
}

func TestFiles_Open(t *testing.T) {
	client, mocks := getMocks(t)

	mockSftpFile := sftp.File{}

	testCases := []struct {
		desc     string
		name     string
		expFile  File.File
		expError error
	}{
		{"File Opened Successfully", "text.csv", sftpFile{File: &mockSftpFile, logger: mocks.logger}, nil},
		{"File Open Failed", "text.csv", nil, errCreateFile},
	}

	for i, tc := range testCases {
		mocks.client.EXPECT().Open(tc.name).Return(&mockSftpFile, tc.expError)

		openedFile, err := client.Open(tc.name)

		require.Equal(t, tc.expFile, openedFile, "Test[%d] Failed.\n DESC %v", i, tc.desc)
		require.Equal(t, tc.expError, err, "Test[%d] Failed.\n DESC %v", i, tc.desc)
	}
}

func TestFiles_OpenFile(t *testing.T) {
	client, mocks := getMocks(t)

	mockSftpFile := sftp.File{}

	testCases := []struct {
		desc     string
		name     string
		expFile  File.File
		expError error
	}{
		{"File Opened Successfully", "text.csv", sftpFile{File: &mockSftpFile, logger: mocks.logger}, nil},
		{"File Open Failed", "text.csv", nil, errOpenFile},
	}

	for i, tc := range testCases {
		mocks.client.EXPECT().OpenFile(tc.name, 0).Return(&mockSftpFile, tc.expError)

		openedFile, err := client.OpenFile(tc.name, 0, 0)

		require.Equal(t, tc.expFile, openedFile, "Test[%d] Failed.\n DESC %v", i, tc.desc)
		require.Equal(t, tc.expError, err, "Test[%d] Failed.\n DESC %v", i, tc.desc)
	}
}

func TestFiles_ReadDir(t *testing.T) {
	client, mocks := getMocks(t)

	file, _ := os.CreateTemp("temp", "t")
	file.Close()

	info, _ := file.Stat()

	osFile := []os.FileInfo{info}

	testCases := []struct {
		desc     string
		name     string
		expFile  []File.FileInfo
		expError error
	}{
		{"Dir Read Successfully", "text.csv", []File.FileInfo{info}, nil},
		{"Dir Read Failed", "text.csv", nil, errCreateFile},
	}

	for i, tc := range testCases {
		mocks.client.EXPECT().ReadDir(tc.name).Return(osFile, tc.expError)

		createdFile, err := client.ReadDir(tc.name)

		require.Equal(t, tc.expFile, createdFile, "Test[%d] Failed.\n DESC %v", i, tc.desc)
		require.Equal(t, tc.expError, err, "Test[%d] Failed.\n DESC %v", i, tc.desc)
	}
}

func TestFiles_Stat(t *testing.T) {
	client, mocks := getMocks(t)

	file, _ := os.CreateTemp("temp", "t")
	file.Close()

	info, _ := file.Stat()

	testCases := []struct {
		desc     string
		name     string
		expFile  File.FileInfo
		expError error
	}{
		{"File Stat Successfully Returned", "text.csv", info, nil},
		{"File Stat Fetch Failed", "text.csv", nil, errCreateFile},
	}

	for i, tc := range testCases {
		mocks.client.EXPECT().Stat(tc.name).Return(info, tc.expError)

		createdFile, err := client.Stat(tc.name)

		require.Equal(t, tc.expFile, createdFile, "Test[%d] Failed.\n DESC %v", i, tc.desc)
		require.Equal(t, tc.expError, err, "Test[%d] Failed.\n DESC %v", i, tc.desc)
	}
}

// captureOperationLogs returns a FileSystem whose logger records every FileLog
// emitted by sendOperationStats, so tests can assert the operation name and the
// success/error status that observability actually reports.
func captureOperationLogs(t *testing.T) (FileSystem, *MocksftpClient, *[]FileLog) {
	t.Helper()

	ctrl := gomock.NewController(t)

	mockClient := NewMocksftpClient(ctrl)
	mockLogger := NewMockLogger(ctrl)

	logs := make([]FileLog, 0)

	mockLogger.EXPECT().Debug(gomock.Any()).AnyTimes().Do(func(args ...any) {
		if fl, ok := args[0].(*FileLog); ok {
			logs = append(logs, *fl)
		}
	})
	mockLogger.EXPECT().Errorf(gomock.Any(), gomock.Any()).AnyTimes()
	mockLogger.EXPECT().Errorf(gomock.Any()).AnyTimes()

	return FileSystem{logger: mockLogger, client: mockClient}, mockClient, &logs
}

// TestFiles_OperationLogs_NameAndStatus pins the operation name and status that
// each method reports. It regression-guards three defects: Getwd reported STAT,
// MkdirAll reported MKDIR, and a failed OpenFile reported SUCCESS.
func TestFiles_OperationLogs_NameAndStatus(t *testing.T) {
	testCases := []struct {
		desc      string
		setup     func(c *MocksftpClient)
		call      func(f FileSystem)
		expOp     string
		expStatus string
	}{
		{
			desc:      "Getwd reports GETWD, not STAT",
			setup:     func(c *MocksftpClient) { c.EXPECT().Getwd().Return("/home", nil) },
			call:      func(f FileSystem) { _, _ = f.Getwd() },
			expOp:     File.OpGetwd,
			expStatus: statusSuccess,
		},
		{
			desc:      "MkdirAll reports MKDIR_ALL, not MKDIR",
			setup:     func(c *MocksftpClient) { c.EXPECT().MkdirAll("/a/b").Return(nil) },
			call:      func(f FileSystem) { _ = f.MkdirAll("/a/b", 0) },
			expOp:     File.OpMkdirAll,
			expStatus: statusSuccess,
		},
		{
			desc:      "Mkdir still reports MKDIR",
			setup:     func(c *MocksftpClient) { c.EXPECT().Mkdir("/a").Return(nil) },
			call:      func(f FileSystem) { _ = f.Mkdir("/a", 0) },
			expOp:     File.OpMkdir,
			expStatus: statusSuccess,
		},
		{
			desc: "failed OpenFile reports ERROR, not SUCCESS",
			setup: func(c *MocksftpClient) {
				c.EXPECT().OpenFile("x.csv", 0).Return(nil, errOpenFile)
			},
			call:      func(f FileSystem) { _, _ = f.OpenFile("x.csv", 0, 0) },
			expOp:     File.OpOpenFile,
			expStatus: statusError,
		},
		{
			desc:      "ChDir reports CHDIR with ERROR",
			setup:     func(_ *MocksftpClient) {},
			call:      func(f FileSystem) { _ = f.ChDir("/a") },
			expOp:     File.OpChDir,
			expStatus: statusError,
		},
	}

	for i, tc := range testCases {
		fs, client, logs := captureOperationLogs(t)

		tc.setup(client)
		tc.call(fs)

		require.Len(t, *logs, 1, "TEST[%d] Failed. Desc %v", i, tc.desc)
		require.Equal(t, tc.expOp, (*logs)[0].Operation, "TEST[%d] Failed. Desc %v", i, tc.desc)
		require.Equal(t, tc.expStatus, *(*logs)[0].Status, "TEST[%d] Failed. Desc %v", i, tc.desc)
	}
}

// TestFiles_ChDir_ReturnsError guards against ChDir silently reporting success
// for an operation the SFTP client does not implement.
func TestFiles_ChDir_ReturnsError(t *testing.T) {
	files, mocks := getMocks(t)

	mocks.logger.EXPECT().Errorf("Chdir is not implemented for SFTP")

	require.ErrorIs(t, files.ChDir("any"), errChDirNotSupported)
}

func TestNew(t *testing.T) {
	cfg := Config{User: "user", Password: "pass", Host: "localhost", Port: 22}

	fs := New(cfg)

	require.Equal(t, &FileSystem{config: cfg}, fs)
}

func TestFileSystem_UseLogger(t *testing.T) {
	logger := NewMockLogger(gomock.NewController(t))

	testCases := []struct {
		desc      string
		logger    any
		expLogger Logger
	}{
		{desc: "valid logger is set", logger: logger, expLogger: logger},
		{desc: "invalid logger is ignored", logger: "not a logger", expLogger: nil},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			fs := New(Config{})

			fs.UseLogger(tc.logger)

			require.Equal(t, tc.expLogger, fs.logger)
		})
	}
}

func TestFileSystem_UseMetrics(t *testing.T) {
	metrics := NewMockMetrics(gomock.NewController(t))

	testCases := []struct {
		desc       string
		metrics    any
		expMetrics Metrics
	}{
		{desc: "valid metrics is set", metrics: metrics, expMetrics: metrics},
		{desc: "invalid metrics is ignored", metrics: "not metrics", expMetrics: nil},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			fs := New(Config{})

			fs.UseMetrics(tc.metrics)

			require.Equal(t, tc.expMetrics, fs.metrics)
		})
	}
}

func TestFileSystem_Connect_DialError(t *testing.T) {
	testCases := []struct {
		desc string
		cfg  Config
	}{
		// An invalid port makes the dial fail before any network I/O happens.
		{desc: "invalid port", cfg: Config{Host: "localhost", Port: -1}},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			logger := NewMockLogger(gomock.NewController(t))

			logger.EXPECT().Debugf("connecting to SFTP server with host `%v` and port `%v`", tc.cfg.Host, tc.cfg.Port)
			logger.EXPECT().Errorf("failed to connect with sftp with err %v", gomock.Any())

			fs := New(tc.cfg)
			fs.UseLogger(logger)

			fs.Connect()

			require.Nil(t, fs.client)
		})
	}
}

func TestFileSystem_OperationsWithoutClient_ReturnError(t *testing.T) {
	type operation struct {
		name string
		op   string
		call func(fs *FileSystem) (isNil bool, err error)
	}

	operations := []operation{
		{"Create", File.OpCreate, func(fs *FileSystem) (bool, error) { f, err := fs.Create("/a"); return f == nil, err }},
		{"Mkdir", File.OpMkdir, func(fs *FileSystem) (bool, error) { return true, fs.Mkdir("/a", 0) }},
		{"MkdirAll", File.OpMkdirAll, func(fs *FileSystem) (bool, error) { return true, fs.MkdirAll("/a", 0) }},
		{"Open", File.OpOpen, func(fs *FileSystem) (bool, error) { f, err := fs.Open("/a"); return f == nil, err }},
		{"OpenFile", File.OpOpenFile, func(fs *FileSystem) (bool, error) {
			f, err := fs.OpenFile("/a", os.O_RDONLY, 0)

			return f == nil, err
		}},
		{"Remove", File.OpRemove, func(fs *FileSystem) (bool, error) { return true, fs.Remove("/a") }},
		{"RemoveAll", File.OpRemoveAll, func(fs *FileSystem) (bool, error) { return true, fs.RemoveAll("/a") }},
		{"Rename", File.OpRename, func(fs *FileSystem) (bool, error) { return true, fs.Rename("/a", "/b") }},
		{"ReadDir", File.OpReadDir, func(fs *FileSystem) (bool, error) { d, err := fs.ReadDir("/a"); return d == nil, err }},
		{"Stat", File.OpStat, func(fs *FileSystem) (bool, error) { i, err := fs.Stat("/a"); return i == nil, err }},
		{"Getwd", File.OpGetwd, func(fs *FileSystem) (bool, error) { s, err := fs.Getwd(); return s == "", err }},
	}

	scenarios := []struct {
		desc    string
		connect bool
	}{
		{desc: "connect failed", connect: true},
		{desc: "never connected", connect: false},
	}

	for _, sc := range scenarios {
		for _, o := range operations {
			t.Run(sc.desc+"/"+o.name, func(t *testing.T) {
				logger := NewMockLogger(gomock.NewController(t))

				// An invalid port makes the dial fail before any network I/O happens.
				fs := New(Config{Host: "localhost", Port: -1})
				fs.UseLogger(logger)

				if sc.connect {
					logger.EXPECT().Debugf(gomock.Any(), gomock.Any(), gomock.Any())
					logger.EXPECT().Errorf(gomock.Any(), gomock.Any())

					fs.Connect()
				}

				var logged []*FileLog

				logger.EXPECT().Debug(gomock.Any()).Do(func(args ...any) {
					for _, a := range args {
						if fl, ok := a.(*FileLog); ok {
							logged = append(logged, fl)
						}
					}
				}).Times(1)

				var (
					isNil bool
					err   error
				)

				require.NotPanics(t, func() { isNil, err = o.call(fs) })
				require.ErrorIs(t, err, errSFTPClientNotConnected)
				require.True(t, isNil, "no result expected on error")

				require.Len(t, logged, 1)
				require.Equal(t, o.op, logged[0].Operation)
				require.Equal(t, statusError, *logged[0].Status)
			})
		}
	}
}
