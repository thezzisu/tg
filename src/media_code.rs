//! Locate the WeChat media-decryption `code` when it is not available from the
//! kvcomm statistic filename.
//!
//! Background: up to WeChat 4.0.x the kvcomm directory contained a file named
//! `key_<code>_<build>_..._input.statistic`, so the `code` used to derive the
//! AES/XOR media keys could be read straight from the filename. WeChat 4.1.x
//! renamed these files to `<uid>_<build>_..._input.statistic` (with `uid` = 0),
//! dropping the `code` from every on-disk artifact. The `code` now only lives in
//! the running client's process memory.
//!
//! Strategy (version independent): scan the WeChat process memory for candidate
//! integers and, for each candidate, attempt to decrypt the first AES block of a
//! local V2 `.dat` media file. The candidate whose derived key turns that block
//! into a recognizable image header (JPEG/PNG/GIF/WEBP/...) is the real `code`.
//! Because validation relies on the actual V2 `.dat` crypto rather than on any
//! offset or signature, it keeps working across WeChat versions.
//!
//! The resolved `code` is cached under the tg state dir so subsequent media
//! commands skip the scan.

use std::path::Path;
use std::time::{SystemTime, UNIX_EPOCH};

use serde::{Deserialize, Serialize};

use crate::media_decrypt::V2_MAGIC;
use crate::paths;

/// Cached media `code` is trusted for this long when no local sample is
/// available to re-validate it against.
const CACHE_TTL_SECS: u64 = 24 * 60 * 60;

/// Candidate integers below this are skipped: the media `code` is a large random
/// 32-bit value, so this only filters out small counters/flags to speed scans.
#[cfg_attr(not(target_os = "linux"), allow(dead_code))]
const MIN_CODE: u64 = 0x1_0000;

#[derive(Serialize, Deserialize)]
struct CachedCode {
    account: String,
    code: u64,
    ts: u64,
}

/// Resolve the media `code` for `account`, validating against local V2 image
/// `.dat` samples found under `telegram_base`.
///
/// Resolution order: validated cache → process-memory scan. Callers should try
/// the kvcomm filename path first (older WeChat) before falling back here.
pub(crate) fn find_media_code(telegram_base: &Path, account: &str) -> Result<u64, String> {
    let samples = find_sample_blocks(telegram_base);

    if let Some(cached) = load_cached_code(account) {
        let usable = if samples.is_empty() {
            now_secs().saturating_sub(cached.ts) < CACHE_TTL_SECS
        } else {
            code_matches_all(cached.code, account.as_bytes(), &samples)
        };
        if usable {
            log::info!("Using cached media code for {}", account);
            return Ok(cached.code);
        }
    }

    if samples.is_empty() {
        return Err(
            "No local V2 image .dat file found to validate the media code against".to_string(),
        );
    }

    let code = scan_process_for_code(account, &samples)?;
    store_cached_code(account, code);
    Ok(code)
}

/// A candidate is the real `code` only if it decrypts the first AES block of
/// every collected image sample to a recognizable image header. Using several
/// independent images makes a false positive astronomically unlikely.
fn code_matches_all(code: u64, account: &[u8], samples: &[[u8; 16]]) -> bool {
    samples
        .iter()
        .all(|block| code_validates(code, account, block))
}

/// Decimal-format `value` into `buf` without heap allocation, returning the
/// written slice.
fn write_decimal(mut value: u64, buf: &mut [u8; 20]) -> &[u8] {
    if value == 0 {
        buf[0] = b'0';
        return &buf[..1];
    }
    let mut i = buf.len();
    while value > 0 {
        i -= 1;
        buf[i] = b'0' + (value % 10) as u8;
        value /= 10;
    }
    &buf[i..]
}

/// Derive the AES key for `code`+`account` and check whether the (already
/// extracted) first AES cipher block decrypts to a recognizable image header.
///
/// Hot path: avoids all heap allocation so it can run across hundreds of
/// millions of candidates.
fn code_validates(code: u64, account: &[u8], aes_block: &[u8; 16]) -> bool {
    use aes::cipher::{Block, BlockCipherDecrypt, KeyInit};
    use aes::Aes128;
    use md5::{Digest, Md5};

    let mut numbuf = [0u8; 20];
    let digits = write_decimal(code, &mut numbuf);

    let mut hasher = Md5::new();
    hasher.update(digits);
    hasher.update(account);
    let digest = hasher.finalize();

    // tg's media key is the ASCII of the md5 hex string's first 16 chars, i.e.
    // the lowercase hex of the digest's first 8 bytes.
    const HEX: &[u8; 16] = b"0123456789abcdef";
    let mut key = [0u8; 16];
    for i in 0..8 {
        key[i * 2] = HEX[(digest[i] >> 4) as usize];
        key[i * 2 + 1] = HEX[(digest[i] & 0x0f) as usize];
    }

    let cipher = Aes128::new_from_slice(&key).expect("AES-128 key is 16 bytes");
    let mut block = *aes_block;
    let blk: &mut Block<Aes128> = (&mut block).into();
    cipher.decrypt_block(blk);

    looks_like_image_header(&block)
}

/// Strict media-header check used to confirm a candidate `code`. Stricter than
/// `media_decrypt::detect_ext` so random AES output is overwhelmingly unlikely
/// to pass (each accepted signature is at least ~28 bits).
///
/// Recognizes every format WeChat stores under an `Img` directory, including its
/// custom `wxgf` (HEVC) container used for full-size photos.
fn looks_like_image_header(b: &[u8]) -> bool {
    if b.len() < 12 {
        return false;
    }
    // PNG (8-byte signature)
    if b[..8] == [0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A] {
        return true;
    }
    // JPEG: FF D8 FF + a plausible first marker
    if b[0] == 0xFF
        && b[1] == 0xD8
        && b[2] == 0xFF
        && matches!(
            b[3],
            0xE0 | 0xE1
                | 0xE2
                | 0xE3
                | 0xE8
                | 0xEC
                | 0xED
                | 0xEE
                | 0xDB
                | 0xC0
                | 0xC2
                | 0xC4
                | 0xFE
        )
    {
        return true;
    }
    // GIF87a / GIF89a
    if &b[..4] == b"GIF8" && (b[4] == b'7' || b[4] == b'9') && b[5] == b'a' {
        return true;
    }
    // RIFF....WEBP
    if &b[..4] == b"RIFF" && &b[8..12] == b"WEBP" {
        return true;
    }
    // ISO-BMFF (mp4/heic/avif/...) "ftyp"
    if &b[4..8] == b"ftyp" {
        return true;
    }
    // WeChat custom full-size image container ("wxgf").
    let wxgf = crate::dictionary::sticker_magic();
    if b.len() >= wxgf.len() && &b[..wxgf.len()] == wxgf {
        return true;
    }
    false
}

/// Number of distinct image samples to collect for validation.
const MAX_SAMPLES: usize = 3;

/// Walk `telegram_base` for V2 image `.dat` files and return the first AES
/// cipher block (16 bytes) of up to [`MAX_SAMPLES`] distinct images.
///
/// Only files inside an `Img` directory are used: WeChat stores photos there, so
/// the correct `code` is guaranteed to decrypt their header to a real image
/// signature. Other media (voice/video/sticker) would not, which would make
/// validation reject even the right `code`.
fn find_sample_blocks(telegram_base: &Path) -> Vec<[u8; 16]> {
    const MAX_VISITS: usize = 200_000;
    let mut visits = 0usize;
    let mut samples: Vec<[u8; 16]> = Vec::new();

    // `msg` holds both regular attachments and forwarded-record (Rec) images.
    let roots = [telegram_base.join("msg"), telegram_base.to_path_buf()];
    let mut stack: Vec<std::path::PathBuf> = Vec::new();
    for root in roots {
        if root.is_dir() {
            stack.push(root);
        }
    }

    while let Some(dir) = stack.pop() {
        let in_img_dir = dir
            .file_name()
            .and_then(|n| n.to_str())
            .map(|n| n.eq_ignore_ascii_case("Img"))
            .unwrap_or(false);

        let Ok(entries) = std::fs::read_dir(&dir) else {
            continue;
        };
        for entry in entries.flatten() {
            if visits >= MAX_VISITS {
                return samples;
            }
            visits += 1;
            let path = entry.path();
            let Ok(file_type) = entry.file_type() else {
                continue;
            };
            if file_type.is_dir() {
                stack.push(path);
                continue;
            }
            if !file_type.is_file() || !in_img_dir {
                continue;
            }
            if let Some(block) = sample_block_from_file(&path) {
                if !samples.contains(&block) {
                    samples.push(block);
                    if samples.len() >= MAX_SAMPLES {
                        return samples;
                    }
                }
            }
        }
    }
    samples
}

/// Read the first AES cipher block from a V2 `.dat` file if it qualifies as a
/// validation sample (V2 magic and a full first AES block).
fn sample_block_from_file(path: &Path) -> Option<[u8; 16]> {
    use std::io::Read;

    let mut file = std::fs::File::open(path).ok()?;
    let mut head = [0u8; 31];
    let mut read = 0usize;
    while read < head.len() {
        match file.read(&mut head[read..]) {
            Ok(0) => break,
            Ok(n) => read += n,
            Err(_) => return None,
        }
    }
    if read < head.len() {
        return None;
    }
    if head[..6] != V2_MAGIC {
        return None;
    }
    // aesLen must cover a full first cipher block, otherwise data[15..31] is not
    // pure AES ciphertext.
    let aes_len = u32::from_le_bytes([head[6], head[7], head[8], head[9]]) as usize;
    if aes_len < 16 {
        return None;
    }
    let mut block = [0u8; 16];
    block.copy_from_slice(&head[15..31]);
    Some(block)
}

fn now_secs() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_secs())
        .unwrap_or(0)
}

fn cache_path() -> std::path::PathBuf {
    paths::default_state_dir().join("media_code")
}

fn load_cached_code(account: &str) -> Option<CachedCode> {
    let data = std::fs::read_to_string(cache_path()).ok()?;
    let cached: CachedCode = serde_json::from_str(&data).ok()?;
    (cached.account == account).then_some(cached)
}

fn store_cached_code(account: &str, code: u64) {
    let path = cache_path();
    if let Some(parent) = path.parent() {
        if paths::ensure_private_dir(parent).is_err() {
            return;
        }
    }
    let cached = CachedCode {
        account: account.to_string(),
        code,
        ts: now_secs(),
    };
    if let Ok(json) = serde_json::to_string(&cached) {
        if std::fs::write(&path, json).is_ok() {
            restrict_file_permissions(&path);
        }
    }
}

#[cfg(unix)]
fn restrict_file_permissions(path: &Path) {
    use std::os::unix::fs::PermissionsExt;
    let _ = std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o600));
}

#[cfg(not(unix))]
fn restrict_file_permissions(_path: &Path) {}

#[cfg(target_os = "linux")]
fn scan_process_for_code(account: &str, samples: &[[u8; 16]]) -> Result<u64, String> {
    let pid = crate::scanner::telegram_pid()
        .map_err(|e| format!("Cannot find WeChat process for media code scan: {}", e))?;
    log::info!(
        "Scanning WeChat process memory (PID {}) for media code",
        pid
    );
    linux::scan(pid, account.as_bytes(), samples)
}

#[cfg(not(target_os = "linux"))]
fn scan_process_for_code(_account: &str, _samples: &[[u8; 16]]) -> Result<u64, String> {
    Err("Process-memory media code scanning is only supported on Linux".to_string())
}

#[cfg(target_os = "linux")]
mod linux {
    use super::{code_validates, MIN_CODE};
    use std::fs::{self, File};
    use std::io::{Read, Seek, SeekFrom};

    const CHUNK: usize = 4 * 1024 * 1024;
    /// Skip mappings larger than this (graphics/audio buffers); the code lives in
    /// ordinary heap/anonymous memory.
    const MAX_REGION: u64 = 1024 * 1024 * 1024;

    pub(super) fn scan(pid: i32, account: &[u8], samples: &[[u8; 16]]) -> Result<u64, String> {
        let primary = samples
            .first()
            .ok_or_else(|| "No image sample available for media code scan".to_string())?;
        let rest = &samples[1..];

        let maps_path = format!("/proc/{}/maps", pid);
        let mem_path = format!("/proc/{}/mem", pid);
        let maps = fs::read_to_string(&maps_path)
            .map_err(|e| format!("Cannot read {}: {}", maps_path, e))?;
        let mut mem = File::open(&mem_path).map_err(|e| {
            format!(
                "Cannot open {}: {}. Run the command as a user able to read WeChat's memory.",
                mem_path, e
            )
        })?;

        // A candidate must clear the cheap primary check, then confirm against
        // every remaining sample to rule out a chance collision.
        let accept = |code: u64| -> bool {
            code >= MIN_CODE
                && code_validates(code, account, primary)
                && rest.iter().all(|s| code_validates(code, account, s))
        };

        let mut buf = vec![0u8; CHUNK];
        for line in maps.lines() {
            let Some((start, end)) = scannable_region(line) else {
                continue;
            };
            if end - start > MAX_REGION {
                continue;
            }

            let mut offset = start;
            while offset < end {
                let to_read = ((end - offset).min(CHUNK as u64)) as usize;
                if mem.seek(SeekFrom::Start(offset)).is_err() {
                    break;
                }
                let read = match mem.read(&mut buf[..to_read]) {
                    Ok(0) => break,
                    Ok(n) => n,
                    Err(_) => break,
                };

                let usable = read - (read % 4);
                if usable == 0 {
                    offset += read.max(1) as u64;
                    continue;
                }

                let chunk = &buf[..usable];
                let mut i = 0;
                while i + 4 <= usable {
                    let le =
                        u32::from_le_bytes([chunk[i], chunk[i + 1], chunk[i + 2], chunk[i + 3]])
                            as u64;
                    if accept(le) {
                        return Ok(le);
                    }
                    let be =
                        u32::from_be_bytes([chunk[i], chunk[i + 1], chunk[i + 2], chunk[i + 3]])
                            as u64;
                    if be != le && accept(be) {
                        return Ok(be);
                    }
                    i += 4;
                }

                // Advance only over the aligned region just processed so a u32 is
                // never split across reads.
                offset += usable as u64;
            }
        }

        Err("Media code not found in WeChat process memory".to_string())
    }

    /// Return the `[start, end)` of a readable+writable anonymous/heap mapping
    /// that may hold the code. File-backed libraries, memfd and device mappings
    /// are skipped to cut both noise and scan time.
    fn scannable_region(line: &str) -> Option<(u64, u64)> {
        let mut parts = line.split_whitespace();
        let range = parts.next()?;
        let perms = parts.next()?;
        // fields: offset dev inode [path]
        let path = parts.nth(3).unwrap_or("");

        let mut perm_chars = perms.chars();
        if perm_chars.next() != Some('r') || perm_chars.next() != Some('w') {
            return None;
        }

        let keep =
            path.is_empty() || path == "[heap]" || path == "[stack]" || path.starts_with("[anon");
        if !keep {
            return None;
        }

        let (start, end) = range.split_once('-')?;
        let start = u64::from_str_radix(start, 16).ok()?;
        let end = u64::from_str_radix(end, 16).ok()?;
        (start < end).then_some((start, end))
    }

    #[cfg(test)]
    mod tests {
        use super::*;

        #[test]
        fn selects_rw_anon_and_heap_only() {
            assert_eq!(
                scannable_region("5d00000000-5d00001000 rw-p 00000000 00:00 0 [heap]"),
                Some((0x5d00000000, 0x5d00001000))
            );
            assert_eq!(
                scannable_region("5d00000000-5d00002000 rw-p 00000000 00:00 0"),
                Some((0x5d00000000, 0x5d00002000))
            );
            assert_eq!(
                scannable_region("5d00000000-5d00002000 rw-p 00000000 00:00 0 [stack]"),
                Some((0x5d00000000, 0x5d00002000))
            );
            // read-only mapping
            assert_eq!(
                scannable_region("5d00000000-5d00002000 r--p 00000000 00:00 0 [heap]"),
                None
            );
            // file-backed library
            assert_eq!(
                scannable_region("5d00000000-5d00002000 rw-p 00000000 00:21 12 /usr/lib/x.so"),
                None
            );
            // memfd graphics/audio buffer
            assert_eq!(
                scannable_region("5d00000000-5d00002000 rw-s 00000000 00:01 99 /memfd:pulseaudio"),
                None
            );
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn write_decimal_matches_to_string() {
        for v in [0u64, 7, 99, 1569355244, u32::MAX as u64] {
            let mut buf = [0u8; 20];
            assert_eq!(write_decimal(v, &mut buf), v.to_string().as_bytes());
        }
    }

    #[test]
    fn looks_like_image_header_accepts_known_magics() {
        assert!(looks_like_image_header(&[
            0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0, 0, 0, 0
        ]));
        assert!(looks_like_image_header(&[
            0xFF, 0xD8, 0xFF, 0xE0, 0, 0x10, b'J', b'F', b'I', b'F', 0, 1
        ]));
        assert!(looks_like_image_header(b"GIF89a000000"));
        assert!(looks_like_image_header(b"RIFF\x00\x00\x00\x00WEBP"));
        assert!(looks_like_image_header(b"\x00\x00\x00\x18ftypavif"));
        // WeChat custom full-size container.
        let mut wxgf = crate::dictionary::sticker_magic().to_vec();
        wxgf.extend_from_slice(b"\x13\x00\x02\x04\x00\x00\x00\x00");
        assert!(looks_like_image_header(&wxgf));
    }

    #[test]
    fn looks_like_image_header_rejects_random_and_short() {
        assert!(!looks_like_image_header(&[0u8; 12]));
        assert!(!looks_like_image_header(&[
            0xFF, 0xD8, 0xFF, 0x00, 0, 0, 0, 0, 0, 0, 0, 0
        ]));
        assert!(!looks_like_image_header(&[0xFF, 0xD8]));
    }

    #[test]
    fn code_validates_matches_known_code_against_synthetic_block() {
        use aes::cipher::{Block, BlockCipherEncrypt, KeyInit};
        use aes::Aes128;
        use md5::{Digest, Md5};

        let code = 1234567890u64;
        let account_str = format!("{}9876543210", crate::dictionary::account_id_prefix());
        let account = account_str.as_bytes();

        // Build the AES key exactly like tg does and encrypt a JPEG header so the
        // scanner's decrypt-and-check round-trips.
        let hexk = hex::encode(Md5::digest([code.to_string().as_bytes(), account].concat()));
        let key = hexk.as_bytes()[..16].to_vec();
        let cipher = Aes128::new_from_slice(&key).unwrap();

        let mut block = [0u8; 16];
        block[..4].copy_from_slice(&[0xFF, 0xD8, 0xFF, 0xE0]);
        let blk: &mut Block<Aes128> = (&mut block).into();
        cipher.encrypt_block(blk);

        assert!(code_validates(code, account, &block));
        assert!(!code_validates(code + 1, account, &block));
    }
}
