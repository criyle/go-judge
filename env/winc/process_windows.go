package winc

import (
	"time"
	"unsafe"

	"github.com/criyle/go-judge/envexec"
	"golang.org/x/sys/windows"
)

var _ envexec.Process = &process{}

type process struct {
	terminated bool
	done       chan struct{}
	result     envexec.RunnerResult
	finishedAt int64
	hJob       windows.Handle
	hProcess   windows.Handle
}

// TerminatedByContext is queried after Result has waited for completion.
func (p *process) TerminatedByContext() bool { return p.terminated && p.result.ExitStatus == 1 }

func (p *process) Done() <-chan struct{} {
	return p.done
}

func (p *process) Result() envexec.RunnerResult {
	<-p.done
	return p.result
}

func (p *process) FinishedAt() int64 {
	<-p.done
	return p.finishedAt
}

func (p *process) Usage() envexec.Usage {
	t, m, _ := getJobObjectUsage(p.hJob)
	return envexec.Usage{
		Time:   t,
		Memory: m,
	}
}

func getJobObjectUsage(hJob windows.Handle) (time.Duration, envexec.Size, error) {
	basicInfo := new(JOBOBJECT_BASIC_ACCOUNTING_INFORMATION)
	if _, err := QueryInformationJobObject(hJob, JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(basicInfo)), uint32(unsafe.Sizeof(*basicInfo)), nil); err != nil {
		return 0, 0, err
	}
	t := time.Duration(basicInfo.TotalUserTime) * 100 // 100 nanosecond tick

	extendedLimitInfo := new(windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION)
	if _, err := QueryInformationJobObject(hJob, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(extendedLimitInfo)), uint32(unsafe.Sizeof(*extendedLimitInfo)), nil); err != nil {
		return 0, 0, err
	}
	m := envexec.Size(extendedLimitInfo.PeakJobMemoryUsed)
	return t, m, nil
}
