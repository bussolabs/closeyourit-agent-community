package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/bussolabs/closeyourit-agent/internal/agent/utils"
)

// GetDataDir returns the path to the data directory for the agent and an error
// if the directory is not valid. Attempts to find the optimal data directory if
// no data directories are provided.
//
// A directory declared with DATA_DIR (CYI_AGENT_DATA_DIR in the container image) is the only
// candidate: if it cannot be used the agent stops with that error instead of falling back to the
// next folder. In a container the next one lives in the container's own layer and disappears with
// it, taking the host credential along: the server would get a new host after every update (CYAG-30).
func GetDataDir(dataDirs ...string) (string, error) {
	if len(dataDirs) > 0 {
		return testDataDirs(dataDirs)
	}

	if dataDir, _ := utils.GetEnv("DATA_DIR"); dataDir != "" {
		return declaredDataDir(dataDir)
	}

	if runtime.GOOS == "windows" {
		dataDirs = append(dataDirs,
			filepath.Join(os.Getenv("APPDATA"), "closeyourit-agent"),
			filepath.Join(os.Getenv("LOCALAPPDATA"), "closeyourit-agent"),
		)
	} else {
		dataDirs = append(dataDirs, "/var/lib/closeyourit-agent")
		if homeDir, err := os.UserHomeDir(); err == nil {
			dataDirs = append(dataDirs, filepath.Join(homeDir, ".config", "closeyourit-agent"))
		}
	}
	return testDataDirs(dataDirs)
}

// declaredDataDir validates the directory declared with DATA_DIR, creating it if missing. It never
// falls back: the error names the directory and says what to fix.
func declaredDataDir(path string) (string, error) {
	valid, err := isValidDataDir(path, true)
	if valid {
		return path, nil
	}
	if err == nil {
		err = errors.New("not writable")
	}
	return "", fmt.Errorf("declared data directory %s (DATA_DIR) is not usable: %w; "+
		"make it writable by the user running the agent (uid %d), the agent does not fall back to another folder",
		path, err, os.Getuid())
}

func testDataDirs(paths []string) (string, error) {
	// first check if the directory exists and is writable
	for _, path := range paths {
		if valid, _ := isValidDataDir(path, false); valid {
			return path, nil
		}
	}
	// if the directory doesn't exist, try to create it
	for _, path := range paths {
		exists, _ := directoryExists(path)
		if exists {
			continue
		}

		if err := os.MkdirAll(path, 0755); err != nil {
			continue
		}

		// Verify the created directory is actually writable
		writable, _ := directoryIsWritable(path)
		if !writable {
			continue
		}

		return path, nil
	}

	return "", errors.New("data directory not found")
}

func isValidDataDir(path string, createIfNotExists bool) (bool, error) {
	exists, err := directoryExists(path)
	if err != nil {
		return false, err
	}

	if !exists {
		if !createIfNotExists {
			return false, nil
		}
		if err = os.MkdirAll(path, 0755); err != nil {
			return false, err
		}
	}

	// Always check if the directory is writable
	writable, err := directoryIsWritable(path)
	if err != nil {
		return false, err
	}
	return writable, nil
}

// directoryExists checks if a directory exists
func directoryExists(path string) (bool, error) {
	// Check if directory exists
	stat, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if !stat.IsDir() {
		return false, fmt.Errorf("%s is not a directory", path)
	}
	return true, nil
}

// directoryIsWritable tests if a directory is writable by creating and removing a temporary file
func directoryIsWritable(path string) (bool, error) {
	testFile := filepath.Join(path, ".write-test")
	file, err := os.Create(testFile)
	if err != nil {
		return false, err
	}
	defer file.Close()
	defer os.Remove(testFile)
	return true, nil
}
