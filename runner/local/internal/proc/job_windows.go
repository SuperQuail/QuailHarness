package proc

import (
	"errors"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// PROC_THREAD_ATTRIBUTE_JOB_LIST (Windows 10+) assigns the job atomically,
// including if the runner dies before it can resume the primary thread.
const jobListAttribute = 0x0002000d
const reapTimeout = 5 * time.Second

func newProcessJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
	if err != nil {
		return 0, errors.Join(err, windows.CloseHandle(job))
	}
	return job, nil
}

func jobEmpty(job windows.Handle) (bool, error) {
	// JOBOBJECT_BASIC_ACCOUNTING_INFORMATION from winnt.h.
	var info struct {
		CPUTime                               [4]int64
		PageFaults, Total, Active, Terminated uint32
	}
	err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil)
	return info.Active == 0, err
}

// Job accounting can reach zero while the last process is still tearing down
// its kernel objects. Hold synchronization handles across termination too.
func jobMembers(job windows.Handle) ([]windows.Handle, error) {
	for size := 32; size <= 1<<20; size *= 2 {
		// JOBOBJECT_BASIC_PROCESS_ID_LIST starts with two DWORDs, then ULONG_PTRs.
		const offset = 8 / unsafe.Sizeof(uintptr(0))
		list := make([]uintptr, uintptr(size)+offset)
		err := windows.QueryInformationJobObject(job, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(&list[0])), uint32(len(list))*uint32(unsafe.Sizeof(list[0])), nil)
		if errors.Is(err, windows.ERROR_MORE_DATA) {
			continue
		}
		if err != nil {
			return nil, err
		}
		count := (*[2]uint32)(unsafe.Pointer(&list[0]))[1]
		var members []windows.Handle
		for _, pid := range list[offset : offset+uintptr(count)] {
			h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
			if err == nil {
				members = append(members, h)
			}
		}
		return members, nil
	}
	return nil, errors.New("job process list too large")
}

func terminateTree(job windows.Handle) (result error) {
	deadline := time.Now().Add(reapTimeout)
	members, err := jobMembers(job)
	defer func() {
		for _, h := range members {
			if e := windows.CloseHandle(h); e != nil {
				result = errors.Join(result, e)
			}
		}
	}()
	if killErr := windows.TerminateJobObject(job, 1); killErr != nil {
		return fmt.Errorf("terminate job: %w", killErr)
	}
	if err != nil {
		return fmt.Errorf("enumerate job: %w", err)
	}
	for _, h := range members {
		remaining := max(0, time.Until(deadline).Milliseconds())
		status, err := windows.WaitForSingleObject(h, uint32(remaining))
		if err != nil {
			return err
		}
		if status != windows.WAIT_OBJECT_0 {
			return errors.New("job member termination not confirmed")
		}
	}
	for {
		empty, err := jobEmpty(job)
		if err != nil {
			return fmt.Errorf("query job: %w", err)
		}
		if empty {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("job termination not confirmed")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
