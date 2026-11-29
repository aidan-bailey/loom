package worker

import (
	"fmt"
	"os"
	"os/user"
	"strconv"
)

// jobUser is the account a job runs as: loomjob once the worker has
// bootstrapped, or the current user under --no-bootstrap. A job's environment
// and credential are built from it.
type jobUser struct {
	Name string
	UID  uint32
	GID  uint32
	Home string
}

// currentUser is the user this process runs as, the job user of
// --no-bootstrap. A user the passwd database lacks (a build sandbox) is named
// by its ID, and its home is $HOME's.
func currentUser() (jobUser, error) {
	uid, gid := os.Geteuid(), os.Getegid()
	u := jobUser{Name: strconv.Itoa(uid), UID: uint32(uid), GID: uint32(gid)}
	if found, err := user.LookupId(strconv.Itoa(uid)); err == nil {
		u.Name, u.Home = found.Username, found.HomeDir
	}
	if u.Home == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return jobUser{}, fmt.Errorf("find the home directory of user %d: %w", uid, err)
		}
		u.Home = home
	}
	return u, nil
}
