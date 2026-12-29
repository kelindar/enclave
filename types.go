package enclave

import driver "github.com/kelindar/enclave/internal/driver"

type Ref = driver.SandboxRef
type Command = driver.Command
type Result = driver.Result
type Status = driver.Status
type State = driver.State
type Error = driver.Error
type Outcome = driver.Outcome

const UnknownState = driver.UnknownState
const Pending = driver.Pending
const Running = driver.Running
const Stopped = driver.Stopped
const Paused = driver.Paused
const Failed = driver.Failed
const NotDispatched = driver.NotDispatched
const Rejected = driver.Rejected
const Confirmed = driver.Confirmed
const Unknown = driver.Unknown

var ErrInvalid = driver.ErrInvalid
var ErrUnsupported = driver.ErrUnsupported
var ErrNotFound = driver.ErrNotFound
var ErrConflict = driver.ErrConflict
var ErrAuth = driver.ErrAuth
var ErrRateLimit = driver.ErrRateLimit
var ErrTemporary = driver.ErrTemporary
var ErrUnknown = driver.ErrUnknown
var ErrState = driver.ErrState
var ErrStale = driver.ErrStale
