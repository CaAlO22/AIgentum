//! A video is a single mutable atlas sprite, never an entry in the still
//! image/animated frame caches. Demand and output queues both have depth one.
use super::RenderState;
use ::window::bitmaps::atlas::Sprite;
use ::window::{BitmapImage, Image};
use anyhow::{ensure, Context};
use std::cell::RefCell;
use std::io::{BufRead, BufReader, Read};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::rc::Rc;
use std::sync::mpsc::{sync_channel, Receiver, SyncSender, TryRecvError};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

const TICK: Duration = Duration::from_nanos(1_000_000_000 / 30);
const LIMIT: usize = 1280;
type Process = Arc<Mutex<Option<Child>>>;

struct Frame {
    width: usize,
    height: usize,
    pixels: Vec<u8>,
    timestamp: f64,
}

pub(super) struct Video {
    path: PathBuf,
    player: RefCell<Option<Player>>,
}

impl Video {
    pub(super) fn new(path: &str) -> anyhow::Result<Rc<Self>> {
        let path = PathBuf::from(path);
        ensure!(
            path.is_absolute() && path.is_file(),
            "video must be a local file"
        );
        Ok(Rc::new(Self {
            path,
            player: RefCell::new(None),
        }))
    }

    pub(super) fn same_file(&self, other: &Self) -> bool {
        self.path == other.path
    }

    pub(super) fn render(
        &self,
        state: &RenderState,
    ) -> anyhow::Result<(Option<Sprite>, Option<Instant>)> {
        let mut slot = self.player.borrow_mut();
        if slot.is_none() {
            *slot = Some(Player::start(self.path.clone())?);
        }
        slot.as_mut().unwrap().render(state)
    }
}

struct Player {
    demand: SyncSender<()>,
    frames: Receiver<Frame>,
    child: Process,
    due: Instant,
    sprite: Option<Sprite>,
    current: Option<(Image, f64)>,
    dirty: bool,
    stopped: bool,
    last_time: Option<f64>,
    logged_loop: bool,
}

impl Player {
    fn start(path: PathBuf) -> anyhow::Result<Self> {
        let (demand, requests) = sync_channel(1);
        let (output, frames) = sync_channel(1);
        let child = Process::default();
        let process = Arc::clone(&child);
        std::thread::Builder::new()
            .name("video-background".into())
            .spawn(move || {
                if let Err(err) = decode(&path, &requests, &output, &process) {
                    log::error!("Video background stopped: {err:#}");
                }
                stop_child(&process);
            })?;
        Ok(Self {
            demand,
            frames,
            child,
            due: Instant::now(),
            sprite: None,
            current: None,
            dirty: false,
            stopped: false,
            last_time: None,
            logged_loop: false,
        })
    }

    fn render(&mut self, state: &RenderState) -> anyhow::Result<(Option<Sprite>, Option<Instant>)> {
        let mut cache = state.glyph_cache.borrow_mut();
        if let Some(sprite) = &self.sprite {
            if !Rc::ptr_eq(&sprite.texture, &cache.atlas.texture()) {
                self.sprite = None;
            }
        }
        let now = Instant::now();
        if !self.stopped && now >= self.due {
            self.due += TICK;
            if self.due <= now {
                self.due = now + TICK;
            }
            let frame = self.frames.try_recv();
            let _ = self.demand.try_send(());
            match frame {
                Ok(frame) => {
                    self.current = Some((
                        Image::from_raw(frame.width, frame.height, frame.pixels),
                        frame.timestamp,
                    ));
                    self.dirty = true;
                }
                Err(TryRecvError::Empty) => (),
                Err(TryRecvError::Disconnected) => self.stopped = true,
            }
        }
        // The first allocation may cause a paint retry with a larger atlas.
        // Retain exactly one CPU frame so a retry can upload it immediately,
        // even if the presentation clock has not reached the next frame.
        if let Some((image, timestamp)) = &self.current {
            let (w, h) = image.image_dimensions();
            match &self.sprite {
                Some(s) if s.coords.width() as usize == w && s.coords.height() as usize == h => {
                    if self.dirty {
                        s.texture.write(s.coords, image);
                    }
                }
                _ => self.sprite = Some(cache.atlas.allocate(image)?),
            }
            if self.dirty {
                if let Some(previous) = self.last_time {
                    if !self.logged_loop && *timestamp + 0.1 < previous {
                        log::info!("Video background looped at {:.3}s", previous);
                        self.logged_loop = true;
                    }
                } else {
                    log::info!("Video background first frame uploaded {w}x{h}");
                }
                self.last_time = Some(*timestamp);
                self.dirty = false;
            }
        }
        Ok((self.sprite.clone(), (!self.stopped).then_some(self.due)))
    }
}

fn stop_child(child: &Process) {
    if let Some(mut cmd) = child.lock().unwrap().take() {
        let _ = cmd.kill();
        let _ = cmd.wait();
    }
}

impl Drop for Player {
    fn drop(&mut self) {
        // Unblock a pipe read, including when closing a paused background.
        if let Some(child) = self.child.lock().unwrap().as_mut() {
            let _ = child.kill();
        }
        log::info!("Video background released");
    }
}

fn decode(
    path: &Path,
    requests: &Receiver<()>,
    output: &SyncSender<Frame>,
    child: &Process,
) -> anyhow::Result<()> {
    #[cfg(windows)]
    if std::env::var_os("AIGENTUM_VIDEO_BACKEND").as_deref() != Some(std::ffi::OsStr::new("ffmpeg"))
    {
        match native::play(path, requests, output) {
            Ok(()) => return Ok(()),
            Err(err) => log::warn!("Media Foundation: {err:#}. Trying FFmpeg"),
        }
    }

    // Read a single raw RGBA frame for each presentation request. Once the
    // window stops painting, the bounded stdout pipe stalls the decoder.
    let exe = PathBuf::from(std::env::var_os("AIGENTUM_VIDEO_FFMPEG").context("FFmpeg not found")?);
    ensure!(exe.is_absolute() && exe.is_file(), "FFmpeg unavailable");
    let mut cmd = Command::new(exe);
    cmd.env_clear();
    for key in [
        "SystemRoot",
        "TEMP",
        "TMP",
        "HOME",
        "XDG_RUNTIME_DIR",
        "DISPLAY",
        "WAYLAND_DISPLAY",
        "XAUTHORITY",
        "LIBVA_DRIVER_NAME",
    ] {
        if let Some(value) = std::env::var_os(key) {
            cmd.env(key, value);
        }
    }
    #[cfg(windows)]
    {
        use std::os::windows::process::CommandExt;
        cmd.creation_flags(0x08000000);
    }
    cmd.args([
        "-nostdin",
        "-v",
        "error",
        "-stream_loop",
        "-1",
        "-hwaccel",
        "auto",
        "-protocol_whitelist",
        "file",
        "-format_whitelist",
        "mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,avi,asf,mpeg,mpegts,flv,ogg",
        "-i",
    ])
    .arg(path)
    .args([
        "-map",
        "0:V:0",
        "-an",
        "-sn",
        "-dn",
        "-vf",
        r"fps=30,scale=min(1280\,iw):min(1280\,ih):force_original_aspect_ratio=decrease",
        "-pix_fmt",
        "rgba",
        "-c:v",
        "pam",
        "-threads",
        "1",
        "-f",
        "image2pipe",
        "pipe:1",
    ])
    .stdin(Stdio::null())
    .stderr(Stdio::null())
    .stdout(Stdio::piped());
    let mut proc = cmd.spawn()?;
    let mut stream = BufReader::new(proc.stdout.take().unwrap());
    child.lock().unwrap().replace(proc);
    log::info!("Video background FFmpeg hardware auto");
    let mut count = 0u64;
    while requests.recv().is_ok() {
        let mut frame = read_frame(&mut stream)?;
        frame.timestamp = (count as f64) / 30.;
        if output.send(frame).is_err() {
            break;
        }
        count += 1;
    }
    Ok(())
}

// FFmpeg's PAM transport carries dimensions without a second probe process.
fn read_frame(input: &mut impl BufRead) -> anyhow::Result<Frame> {
    let mut header = String::new();
    let mut bounded = input.take(256);
    while !header.ends_with("ENDHDR\n") {
        ensure!(
            bounded.read_line(&mut header)? != 0,
            "invalid video frame header"
        );
    }
    let mut lines = header.lines();
    ensure!(lines.next() == Some("P7"), "invalid video frame");
    let width: usize = lines
        .next()
        .and_then(|s| s.strip_prefix("WIDTH "))
        .context("width")?
        .parse()?;
    let height: usize = lines
        .next()
        .and_then(|s| s.strip_prefix("HEIGHT "))
        .context("height")?
        .parse()?;
    ensure!(
        (1..=LIMIT).contains(&width)
            && (1..=LIMIT).contains(&height)
            && lines.next() == Some("DEPTH 4")
            && lines.next() == Some("MAXVAL 255"),
        "invalid RGBA dimensions"
    );
    let mut pixels = vec![0; width * height * 4];
    input.read_exact(&mut pixels)?;
    Ok(Frame {
        width,
        height,
        pixels,
        timestamp: 0.,
    })
}

#[cfg(windows)]
mod native {
    use super::*;
    use std::ffi::c_void;
    use std::sync::mpsc::RecvTimeoutError;

    extern "C" {
        fn ag_video_open(url: *const u16, player: *mut *mut c_void) -> i32;
        fn ag_video_poll(
            player: *mut c_void,
            pixels: *mut u8,
            capacity: usize,
            w: *mut u32,
            h: *mut u32,
            time: *mut f64,
        ) -> i32;
        fn ag_video_pause(player: *mut c_void);
        fn ag_video_close(player: *mut c_void);
    }

    struct Session(*mut c_void);
    impl Drop for Session {
        fn drop(&mut self) {
            unsafe { ag_video_close(self.0) }
        }
    }

    pub(super) fn play(
        path: &Path,
        requests: &Receiver<()>,
        output: &SyncSender<Frame>,
    ) -> anyhow::Result<()> {
        // Media Engine accepts a UTF-16 filesystem path. Percent-escaped
        // non-ASCII file URLs can be interpreted as literal file names.
        use std::os::windows::ffi::OsStrExt;
        let wide: Vec<_> = path.as_os_str().encode_wide().chain(Some(0)).collect();
        let mut ptr = std::ptr::null_mut();
        let hr = unsafe { ag_video_open(wide.as_ptr(), &mut ptr) };
        ensure!(hr >= 0 && !ptr.is_null(), "open failed: {hr:#x}");
        let session = Session(ptr);
        log::info!("Video background Media Foundation D3D11");
        let mut scratch = vec![0u8; LIMIT * LIMIT * 4];
        let mut started = false;
        let mut waiting = Instant::now();
        loop {
            match requests.recv_timeout(Duration::from_millis(350)) {
                Err(RecvTimeoutError::Disconnected) => return Ok(()),
                Err(RecvTimeoutError::Timeout) => {
                    unsafe { ag_video_pause(session.0) };
                    waiting = Instant::now();
                    continue;
                }
                Ok(()) => (),
            }
            let (mut w, mut h, mut timestamp) = (0, 0, 0.);
            // Both sides bound each dimension to LIMIT before copying pixels.
            let hr = unsafe {
                ag_video_poll(
                    session.0,
                    scratch.as_mut_ptr(),
                    scratch.len(),
                    &mut w,
                    &mut h,
                    &mut timestamp,
                )
            };
            ensure!(hr >= 0, "decode failed: {hr:#x}");
            if hr != 0 {
                ensure!(
                    started || waiting.elapsed() < Duration::from_secs(5),
                    "first frame timed out"
                );
                continue;
            }
            started = true;
            let (width, height) = (w as usize, h as usize);
            let pixels = scratch[..width * height * 4].to_vec();
            if output
                .send(Frame {
                    width,
                    height,
                    pixels,
                    timestamp,
                })
                .is_err()
            {
                return Ok(());
            }
        }
    }
}
