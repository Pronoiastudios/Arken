package agent

import "harness/tools"

func (a *Agent) Jobs() *tools.JobManager { return a.reg.Jobs() }
