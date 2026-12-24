use crate::{Child, ChildKiller, ExitStatus};
use anyhow::Context as _;
use std::io::{Error as IoError, Result as IoResult};
use std::os::windows::io::{AsRawHandle, RawHandle};
use std::pin::Pin;
use std::sync::Mutex;
use std::task::{Context, Poll};
use std::collections::{HashMap, HashSet};
use std::mem;
use windows_sys::Win32::Foundation::{CloseHandle, INVALID_HANDLE_VALUE, STILL_ACTIVE, HANDLE};
use windows_sys::Win32::System::Diagnostics::ToolHelp::{
    CreateToolhelp32Snapshot, Process32FirstW, Process32NextW, PROCESSENTRY32W,
    TH32CS_SNAPPROCESS,
};
use windows_sys::Win32::System::Threading::{
    GetExitCodeProcess, GetProcessId, OpenProcess, TerminateProcess, WaitForSingleObject,
    PROCESS_TERMINATE, INFINITE,
};

pub mod conpty;
mod procthreadattr;
mod pseudocon;

use filedescriptor::OwnedHandle;

#[derive(Debug)]
pub struct WinChild {
    proc: Mutex<OwnedHandle>,
}


/// Pure graph traversal: returns descendants-before-parents PID order for `root` from (pid, ppid) pairs.
fn collect_tree_pids_postorder(pairs: &[(u32, u32)], root: u32) -> Vec<u32> {
    let mut children: HashMap<u32, Vec<u32>> = HashMap::new();
    for &(pid, ppid) in pairs {
        if pid != 0 {
            children.entry(ppid).or_default().push(pid);
        }
    }
    let self_pid = std::process::id();
    let mut order = Vec::new();
    let mut visited = HashSet::new();
    let mut stack = vec![(root, false)];
    visited.insert(root);
    while let Some((pid, processed)) = stack.pop() {
        if processed {
            order.push(pid);
            continue;
        }
        stack.push((pid, true));
        if let Some(kids) = children.get(&pid) {
            for &k in kids.iter().rev() {
                if k != 0 && k != self_pid && visited.insert(k) {
                    stack.push((k, false));
                }
            }
        }
    }
    order
}

/// Terminate descendant processes bottom-up, then the root process itself.
/// WezTerm originally only called TerminateProcess on the shell handle, leaving
/// MSYS foreground children (vim, sleep, python, etc.) alive and holding ConPTY open.
fn kill_process_tree_handles(root_handle: HANDLE) {
    unsafe {
        let root_pid = GetProcessId(root_handle);
        if root_pid != 0 {
            let snap = CreateToolhelp32Snapshot(TH32CS_SNAPPROCESS, 0);
            if !snap.is_null() && snap != INVALID_HANDLE_VALUE {
                let mut pairs: Vec<(u32, u32)> = Vec::new();
                let mut pe: PROCESSENTRY32W = mem::zeroed();
                pe.dwSize = mem::size_of::<PROCESSENTRY32W>() as u32;
                if Process32FirstW(snap, &mut pe) != 0 {
                    loop {
                        pairs.push((pe.th32ProcessID, pe.th32ParentProcessID));
                        if Process32NextW(snap, &mut pe) == 0 {
                            break;
                        }
                    }
                }
                let _ = CloseHandle(snap);
                for pid in collect_tree_pids_postorder(&pairs, root_pid) {
                    if pid == 0 || pid == std::process::id() {
                        continue;
                    }
                    let h = OpenProcess(PROCESS_TERMINATE, 0, pid);
                    if !h.is_null() {
                        let _ = TerminateProcess(h, 1);
                        let _ = CloseHandle(h);
                    }
                }
            }
        }
        let _ = TerminateProcess(root_handle, 1);
    }
}

impl WinChild {
    fn is_complete(&mut self) -> IoResult<Option<ExitStatus>> {
        let mut status: u32 = 0;
        let proc = self.proc.lock().unwrap().try_clone().unwrap();
        let res = unsafe { GetExitCodeProcess(proc.as_raw_handle(), &mut status) };
        if res != 0 {
            if status == STILL_ACTIVE as u32 {
                Ok(None)
            } else {
                Ok(Some(ExitStatus::with_exit_code(status)))
            }
        } else {
            Ok(None)
        }
    }

    fn do_kill(&mut self) -> IoResult<()> {
        let proc = self.proc.lock().unwrap().try_clone().unwrap();
        kill_process_tree_handles(proc.as_raw_handle());
        Ok(())
    }
}

impl ChildKiller for WinChild {
    fn kill(&mut self) -> IoResult<()> {
        self.do_kill().ok();
        Ok(())
    }

    fn clone_killer(&self) -> Box<dyn ChildKiller + Send + Sync> {
        let proc = self.proc.lock().unwrap().try_clone().unwrap();
        Box::new(WinChildKiller { proc })
    }
}

#[derive(Debug)]
pub struct WinChildKiller {
    proc: OwnedHandle,
}

impl ChildKiller for WinChildKiller {
    fn kill(&mut self) -> IoResult<()> {
        kill_process_tree_handles(self.proc.as_raw_handle());
        Ok(())
    }

    fn clone_killer(&self) -> Box<dyn ChildKiller + Send + Sync> {
        let proc = self.proc.try_clone().unwrap();
        Box::new(WinChildKiller { proc })
    }
}

impl Child for WinChild {
    fn try_wait(&mut self) -> IoResult<Option<ExitStatus>> {
        self.is_complete()
    }

    fn wait(&mut self) -> IoResult<ExitStatus> {
        if let Ok(Some(status)) = self.try_wait() {
            return Ok(status);
        }
        let proc = self.proc.lock().unwrap().try_clone().unwrap();
        unsafe {
            WaitForSingleObject(proc.as_raw_handle(), INFINITE);
        }
        let mut status: u32 = 0;
        let res = unsafe { GetExitCodeProcess(proc.as_raw_handle(), &mut status) };
        if res != 0 {
            Ok(ExitStatus::with_exit_code(status))
        } else {
            Err(IoError::last_os_error())
        }
    }

    fn process_id(&self) -> Option<u32> {
        let res = unsafe { GetProcessId(self.proc.lock().unwrap().as_raw_handle()) };
        if res == 0 {
            None
        } else {
            Some(res)
        }
    }

    fn as_raw_handle(&self) -> Option<std::os::windows::io::RawHandle> {
        let proc = self.proc.lock().unwrap();
        Some(proc.as_raw_handle())
    }
}

#[cfg(test)]
mod aigentum_tree_tests {
    use super::collect_tree_pids_postorder;

    #[test]
    fn descendants_come_before_parents_and_no_duplicates() {
        // 10 -> (11 -> 13, 12 -> 11 cycle guard)
        let pairs = [(10, 1), (11, 10), (12, 10), (13, 11), (14, 99), (11, 12)];
        let order = collect_tree_pids_postorder(&pairs, 10);
        assert_eq!(order.len(), 4);
        assert_eq!(order.last().copied(), Some(10));
        let pos = |p: u32| order.iter().position(|x| *x == p).unwrap();
        assert!(pos(13) < pos(11));
        assert!(pos(11) < pos(10));
        assert!(pos(12) < pos(10));
        assert!(!order.contains(&14));
    }
}

impl std::future::Future for WinChild {
    type Output = anyhow::Result<ExitStatus>;

    fn poll(mut self: Pin<&mut Self>, cx: &mut Context) -> Poll<anyhow::Result<ExitStatus>> {
        match self.is_complete() {
            Ok(Some(status)) => Poll::Ready(Ok(status)),
            Err(err) => Poll::Ready(Err(err).context("Failed to retrieve process exit status")),
            Ok(None) => {
                struct PassRawHandleToWaiterThread(pub RawHandle);
                unsafe impl Send for PassRawHandleToWaiterThread {}

                let proc = self.proc.lock().unwrap().try_clone()?;
                let handle = PassRawHandleToWaiterThread(proc.as_raw_handle());

                let waker = cx.waker().clone();
                std::thread::spawn(move || {
                    unsafe {
                        WaitForSingleObject(handle.0 as _, INFINITE);
                    }
                    waker.wake();
                });
                Poll::Pending
            }
        }
    }
}
