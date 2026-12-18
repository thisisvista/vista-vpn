//go:build android

package mobile

/*
#include <errno.h>
#include <signal.h>
#include <string.h>
#include <ucontext.h>

#ifndef SYS_SECCOMP
#define SYS_SECCOMP 1
#endif

static struct sigaction previous;

static void refused(int sig, siginfo_t *info, void *context) {
	if (info->si_code != SYS_SECCOMP) {
		if (previous.sa_flags & SA_SIGINFO) {
			previous.sa_sigaction(sig, info, context);
		} else if (previous.sa_handler != SIG_DFL && previous.sa_handler != SIG_IGN) {
			previous.sa_handler(sig);
		}
		return;
	}
	ucontext_t *uc = (ucontext_t *)context;
#if defined(__aarch64__)
	uc->uc_mcontext.regs[0] = (unsigned long long)(-ENOSYS);
#elif defined(__arm__)
	uc->uc_mcontext.arm_r0 = (unsigned long)(-ENOSYS);
#elif defined(__x86_64__)
	uc->uc_mcontext.gregs[REG_RAX] = -ENOSYS;
#elif defined(__i386__)
	uc->uc_mcontext.gregs[REG_EAX] = -ENOSYS;
#endif
}

static int refuseSIGSYS(void) {
	struct sigaction sa;
	memset(&sa, 0, sizeof sa);
	sa.sa_sigaction = refused;
	sa.sa_flags = SA_SIGINFO | SA_ONSTACK;
	sigemptyset(&sa.sa_mask);
	return sigaction(SIGSYS, &sa, &previous);
}

static void restoreSIGSYS(void) {
	sigaction(SIGSYS, &previous, NULL);
}
*/
import "C"

import (
	"os"
	"sync"
)

var pidfdChecked sync.Once

// checkPidfd preflights Go's pidfd support before Aether or another child
// process is started. Android 11 and older may reject pidfd_open through
// seccomp with SIGSYS; in a gomobile process that can terminate the app.
// During Go's one-time probe, translate only seccomp-refused calls to ENOSYS
// so the runtime selects its legacy process-start path.
func checkPidfd() {
	pidfdChecked.Do(func() {
		if C.refuseSIGSYS() != 0 {
			return
		}
		defer C.restoreSIGSYS()
		if p, err := os.FindProcess(os.Getpid()); err == nil {
			_ = p.Release()
		}
	})
}
