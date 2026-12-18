package ftp

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const benchFiles = 10000

// BenchmarkStatObject measures Stat of a folder and of a missing path inside a directory of
// 10k files, on a server without MLST that refuses SIZE for both, as vsftpd does. The file
// needs nothing from the other tests, so it can be copied unchanged onto another branch to
// compare.
func BenchmarkStatObject(b *testing.B) {
	port := startBenchFTPServer(b)

	for _, name := range []string{"big/folder", "big/missing"} {
		b.Run(strings.TrimPrefix(name, "big/"), func(b *testing.B) {
			adapter := &storageAdapter{cfg: &Config{Host: "127.0.0.1", Port: port, User: "test", Password: "test"}}
			require.NoError(b, adapter.Connect(b.Context()))

			b.ReportAllocs()

			for b.Loop() {
				_, err := adapter.StatObject(b.Context(), name)
				if name == "big/folder" {
					require.NoError(b, err)
				} else {
					require.Error(b, err)
				}
			}
		})
	}
}

// startBenchFTPServer starts a server that lists "big" with benchFiles files and a folder, lists
// "big/folder" with one file, and answers like vsftpd: MDTM is advertised and refused with 550 for
// a folder, SIZE gets 550, CWD gets 550 for anything but "big/folder", and LIST of any other path
// is an empty listing.
func startBenchFTPServer(b *testing.B) int {
	b.Helper()

	var big strings.Builder

	big.WriteString("drwxr-xr-x   2 u g 4096 Jan  2  2024 folder\r\n")

	for i := range benchFiles {
		fmt.Fprintf(&big, "-rw-r--r--   1 u g   12 Jan  2  2024 file-%05d.txt\r\n", i)
	}

	lists := map[string]string{
		"big":        big.String(),
		"big/folder": "-rw-r--r--   1 u g   12 Jan  2  2024 inner.txt\r\n",
	}

	ln, err := (&net.ListenConfig{}).Listen(b.Context(), "tcp", "127.0.0.1:0")
	require.NoError(b, err)

	b.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			go serveBenchFTP(conn, lists)
		}
	}()

	addr, ok := ln.Addr().(*net.TCPAddr)
	require.True(b, ok)

	return addr.Port
}

func serveBenchFTP(conn net.Conn, lists map[string]string) {
	defer conn.Close()

	_, _ = io.WriteString(conn, "220 ready\r\n")

	var data net.Listener

	lines := bufio.NewScanner(conn)
	for lines.Scan() {
		verb, arg, _ := strings.Cut(lines.Text(), " ")

		switch verb {
		case "QUIT":
			_, _ = io.WriteString(conn, "221 bye\r\n")

			return
		case "EPSV":
			data = benchPassive(conn)
		case "LIST":
			benchList(conn, data, lists[arg])

			data = nil
		default:
			_, _ = io.WriteString(conn, benchReply(verb, arg))
		}
	}
}

// benchReply answers the commands that need no data connection.
func benchReply(verb, arg string) string {
	switch verb {
	case "USER":
		return "230 logged in\r\n"
	case "TYPE":
		return "200 binary\r\n"
	case "FEAT":
		return "211-Features:\r\n MDTM\r\n211 End\r\n"
	case "SIZE":
		return "550 Could not get file size.\r\n"
	case "MDTM":
		return "550 Could not get file modification time.\r\n"
	case "PWD":
		return "257 \"/\" is the current directory\r\n"
	case "CWD":
		if arg == "/" || arg == "big/folder" {
			return "250 Directory successfully changed.\r\n"
		}

		return "550 Failed to change directory.\r\n"
	default:
		return "502 not implemented\r\n"
	}
}

func benchPassive(conn net.Conn) net.Listener {
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		_, _ = io.WriteString(conn, "425 no data connection\r\n")

		return nil
	}

	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		_ = l.Close()
		_, _ = io.WriteString(conn, "425 no data connection\r\n")

		return nil
	}

	_, _ = fmt.Fprintf(conn, "229 Entering Extended Passive Mode (|||%d|)\r\n", addr.Port)

	return l
}

// benchList sends listing over the data connection. A path with no listing gets an empty one,
// as vsftpd answers for a missing path.
func benchList(conn net.Conn, data net.Listener, listing string) {
	if data == nil {
		_, _ = io.WriteString(conn, "425 no data connection\r\n")

		return
	}

	defer data.Close()

	dc, err := data.Accept()
	if err != nil {
		_, _ = io.WriteString(conn, "425 no data connection\r\n")

		return
	}

	_, _ = io.WriteString(conn, "150 listing\r\n")
	_, _ = io.WriteString(dc, listing)
	_ = dc.Close()
	_, _ = io.WriteString(conn, "226 done\r\n")
}
