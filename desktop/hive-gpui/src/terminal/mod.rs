pub mod pty_host;
pub mod pty_session;
pub mod view;

pub use pty_session::{InteractiveTurnPhase, TerminalLinkTarget, TerminalSession};
pub use view::{
    TerminalAttachment, TerminalAttachmentKind, TerminalView, TerminalViewEvent,
    cleanup_pasted_images_cache, copy_attachment_to_system_clipboard, inspect_pasted_images_cache,
    is_managed_pasted_image_path, read_clipboard_text_robust, shell_escape_path_for_terminal,
};
