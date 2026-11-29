//! Windows consoles: enable ANSI escape sequences in the legacy console so the
//! coloured output of the report renders instead of printing escape codes.

/// Nothing to do on the other platforms: every modern Unix terminal understands
/// ANSI sequences already.
#[cfg(not(windows))]
pub fn enable_ansi() {}

#[cfg(windows)]
pub fn enable_ansi() {
    // The kernel32 functions are linked by default on Windows; declaring them here
    // keeps the crate free of an extra dependency.
    #[link(name = "kernel32")]
    extern "system" {
        fn GetStdHandle(handle: u32) -> *mut core::ffi::c_void;
        fn GetConsoleMode(handle: *mut core::ffi::c_void, mode: *mut u32) -> i32;
        fn SetConsoleMode(handle: *mut core::ffi::c_void, mode: u32) -> i32;
    }

    const STD_OUTPUT_HANDLE: u32 = 0xFFFF_FFF5; // -11 as u32
    const STD_ERROR_HANDLE: u32 = 0xFFFF_FFF4; // -12 as u32
    const ENABLE_VIRTUAL_TERMINAL_PROCESSING: u32 = 0x0004;

    for handle_id in [STD_OUTPUT_HANDLE, STD_ERROR_HANDLE] {
        unsafe {
            let handle = GetStdHandle(handle_id);
            if handle.is_null() {
                continue;
            }
            let mut mode = 0u32;
            if GetConsoleMode(handle, &mut mode) != 0 {
                let _ = SetConsoleMode(handle, mode | ENABLE_VIRTUAL_TERMINAL_PROCESSING);
            }
        }
    }
}
