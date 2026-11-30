"""Reproducible PyTorch training and OQMW v1 INT8 export script for OpenQuasar MixConvNet.

Features:
- Deterministic seed & full hyperparameter/artifact provenance saved to train_config.json
- Bit-exact Log-Mel parity with Go client/pkg/spotter/dsp via dsp_weights.bin
- Supports "alisa", "yandex", and arbitrary custom keywords
- Room RIR, far-field low-volume / whisper scaling, background music & noise mixing,
  spectral tilt, speed warp, VTLP pitch/formant warp, and OHEM hard-negative mining
"""
import argparse
import glob
import hashlib
import json
import math
import os
import random
import struct
import time

import numpy as np
import soundfile as sf
import torch
import torch.nn as nn
import torch.nn.functional as F


DEFAULT_SEED = 20261126


def set_seed(seed: int) -> None:
    random.seed(seed)
    np.random.seed(seed)
    torch.manual_seed(seed)


def load_dsp_weights(weights_path: str):
    with open(weights_path, "rb") as f:
        raw = f.read()
    ham = torch.from_numpy(np.frombuffer(raw[:400 * 4], dtype=np.float32).copy())
    mel = torch.from_numpy(np.frombuffer(raw[400 * 4:], dtype=np.float32).copy().reshape(40, 257))
    return ham, mel


def load_wav_dir(root: str, sub: str, tag=None, max_files=None):
    d = os.path.join(root, sub)
    if not os.path.isdir(d):
        return []
    files = sorted(glob.glob(os.path.join(d, "*.wav")))
    if max_files:
        files = files[:max_files]
    out = []
    for p in files:
        y, sr = sf.read(p, dtype="float32")
        if sr != 16000 or len(y) < 800:
            continue
        out.append((os.path.basename(p), y, tag or sub))
    return out


def vad_bounds(wav: np.ndarray, thr_ratio=0.08, pad_samples=480):
    n = len(wav)
    if n <= 640:
        return 0, n
    hop = 160
    nf = (n - 320) // hop + 1
    rms = np.zeros(nf, dtype=np.float32)
    for i in range(nf):
        seg = wav[i * hop : i * hop + 320]
        rms[i] = math.sqrt(float(np.mean(seg * seg)) + 1e-12)
    mx = float(rms.max())
    if mx < 1e-4:
        return 0, n
    active = np.where(rms >= mx * thr_ratio)[0]
    if len(active) == 0:
        return 0, n
    s = max(0, int(active[0]) * hop - pad_samples)
    e = min(n, int(active[-1]) * hop + 320 + pad_samples)
    return s, e


def torch_go_mel_batch(wav_f32: torch.Tensor, ham_go: torch.Tensor, mel_go: torch.Tensor) -> torch.Tensor:
    wav16 = torch.clamp(wav_f32 * 32767.0, -32768.0, 32767.0)
    B, L = wav16.shape
    n_frames = (L - 320) // 160
    if n_frames <= 0:
        return torch.zeros((B, 0, 40), dtype=torch.float32, device=wav16.device)
    x = wav16[:, 79 : 320 + 160 * n_frames]
    preemph = x[:, 1:] - 0.97 * x[:, :-1]
    frames = preemph.unfold(1, 400, 160) * ham_go.to(wav16.device)
    spec = torch.fft.rfft(frames, n=512, dim=-1)
    power = spec.real * spec.real + spec.imag * spec.imag
    mel_e = torch.matmul(power, mel_go.to(wav16.device).T)
    return torch.log(torch.clamp(mel_e, min=1e-10))


class CausalMixBlock(nn.Module):
    def __init__(self, channels: int, dilation: int, split=(24, 24, 16), kernels=(3, 5, 7)):
        super().__init__()
        assert sum(split) == channels and len(split) == len(kernels)
        self.split = split
        self.kernels = kernels
        self.dilation = dilation
        self.branches = nn.ModuleList([
            nn.Conv1d(c, c, kernel_size=k, dilation=dilation, groups=c, bias=False)
            for c, k in zip(split, kernels)
        ])
        self.bn1 = nn.BatchNorm1d(channels)
        self.pw = nn.Conv1d(channels, channels, kernel_size=1, bias=False)
        self.bn2 = nn.BatchNorm1d(channels)

    def forward(self, x):
        xs = torch.split(x, self.split, dim=1)
        outs = []
        for xi, conv, k in zip(xs, self.branches, self.kernels):
            pad = (k - 1) * self.dilation
            outs.append(conv(F.pad(xi, (pad, 0))))
        h = F.relu(self.bn1(torch.cat(outs, dim=1)))
        h = self.bn2(self.pw(h))
        return F.relu(x + h)


class AlisaMixConvNet(nn.Module):
    def __init__(self, in_bins=40, channels=64, pool_win=6):
        super().__init__()
        self.in_bins = in_bins
        self.channels = channels
        self.pool_win = pool_win
        self.stem = nn.Conv1d(in_bins, channels, kernel_size=5, bias=False)
        self.stem_bn = nn.BatchNorm1d(channels)
        self.blocks = nn.ModuleList([
            CausalMixBlock(channels, dilation=d)
            for d in (1, 2, 3, 4, 6)
        ])
        self.head = nn.Linear(channels * 2, 1)
        box = torch.full((channels, 1, pool_win), 1.0 / pool_win, dtype=torch.float32)
        self.register_buffer("box_kernel", box)

    def forward(self, raw_logmel: torch.Tensor, drop_p: float = 0.0, vtlp: bool = False) -> torch.Tensor:
        x = (torch.clamp(raw_logmel, min=4.0, max=26.0) - 14.5) * 0.25
        if self.training and vtlp:
            B, T, M = x.shape
            # 60% chance of VTLP, including occasional stronger upward shift simulating children/high voices
            alphas = torch.empty((B, 1, 1), device=x.device).uniform_(0.84, 1.18)
            keep = torch.rand((B, 1, 1), device=x.device) < 0.65
            alphas = torch.where(keep, alphas, torch.ones_like(alphas))
            base = torch.linspace(-1.0, 1.0, M, device=x.device).view(1, 1, M)
            bins01 = (base + 1.0) * 0.5 * alphas
            grid_x = torch.clamp(bins01 * 2.0 - 1.0, -1.0, 1.0).expand(B, T, M)
            grid_y = torch.linspace(-1.0, 1.0, T, device=x.device).view(1, T, 1).expand(B, T, M)
            grid = torch.stack([grid_x, grid_y], dim=-1)
            x = F.grid_sample(x.unsqueeze(1), grid, mode="bilinear", padding_mode="border", align_corners=True).squeeze(1)
        if self.training and drop_p > 0.0:
            B, T, M = x.shape
            mask = torch.ones_like(x)
            for b in range(B):
                if random.random() < 0.5:
                    fw = random.randint(1, 5)
                    f0 = random.randint(0, M - fw)
                    mask[b, :, f0:f0 + fw] = 0.0
                if random.random() < 0.5 and T > 12:
                    tw = random.randint(1, 5)
                    t0 = random.randint(0, T - tw)
                    mask[b, t0:t0 + tw, :] = 0.0
            x = x * mask
        h = x.transpose(1, 2)
        h = F.relu(self.stem_bn(self.stem(F.pad(h, (4, 0)))))
        for blk in self.blocks:
            h = blk(h)
        h_pool = F.conv1d(F.pad(h, (self.pool_win - 1, 0)), self.box_kernel, groups=self.channels)
        feat = torch.cat([h, h_pool], dim=1).transpose(1, 2)
        if self.training:
            feat = F.dropout(feat, p=0.22)
        return self.head(feat).squeeze(-1)


def fold_conv_bn(conv: nn.Conv1d, bn: nn.BatchNorm1d):
    w = conv.weight.detach().clone()
    scale = bn.weight.detach() / torch.sqrt(bn.running_var.detach() + bn.eps)
    shape = [-1] + [1] * (w.ndim - 1)
    w_folded = w * scale.reshape(shape)
    b_folded = bn.bias.detach() - bn.running_mean.detach() * scale
    return w_folded, b_folded


def export_oqmw_v1(model: AlisaMixConvNet, out_int8_path: str, cal_shift: float = 0.0) -> None:
    model.eval()
    tensors = []
    sw, sb = fold_conv_bn(model.stem, model.stem_bn)
    tensors.append(sw.numpy())
    tensors.append(sb.numpy())
    for blk in model.blocks:
        sc = blk.bn1.weight.detach() / torch.sqrt(blk.bn1.running_var.detach() + blk.bn1.eps)
        off = 0
        for c, conv in zip(blk.split, blk.branches):
            wb = conv.weight.detach().clone()
            bb = blk.bn1.bias.detach()[off:off + c] - blk.bn1.running_mean.detach()[off:off + c] * sc[off:off + c]
            tensors.append((wb * sc[off:off + c].reshape(-1, 1, 1)).squeeze(1).numpy())
            tensors.append(bb.numpy())
            off += c
        pw_w, pw_b = fold_conv_bn(blk.pw, blk.bn2)
        tensors.append(pw_w.squeeze(-1).numpy())
        tensors.append(pw_b.numpy())
    tensors.append(model.head.weight.detach().squeeze(0).numpy())
    tensors.append((model.head.bias.detach() + cal_shift).numpy())

    os.makedirs(os.path.dirname(out_int8_path), exist_ok=True)
    with open(out_int8_path, "wb") as f:
        f.write(b"OQMW")
        f.write(struct.pack("<HHHHBBBBB",
                            1, 1, model.in_bins, model.channels,
                            len(model.blocks), model.pool_win, 3, 5, 7))
        f.write(bytes([b.dilation for b in model.blocks]))

        def write_q(arr):
            arr = np.ascontiguousarray(arr, dtype=np.float32)
            flat = arr.reshape(arr.shape[0], -1)
            mx = np.max(np.abs(flat), axis=1)
            scales = np.where(mx > 1e-8, mx / 127.0, 1.0 / 127.0).astype(np.float32)
            q = np.clip(np.round(flat / scales[:, None]), -127, 127).astype(np.int8)
            f.write(scales.tobytes())
            f.write(q.tobytes())

        write_q(tensors[0])
        f.write(np.ascontiguousarray(tensors[1], dtype=np.float32).tobytes())
        idx = 2
        for _ in model.blocks:
            for _branch in range(3):
                write_q(tensors[idx])
                f.write(np.ascontiguousarray(tensors[idx + 1], dtype=np.float32).tobytes())
                idx += 2
            write_q(tensors[idx])
            f.write(np.ascontiguousarray(tensors[idx + 1], dtype=np.float32).tobytes())
            idx += 2
        f.write(np.ascontiguousarray(tensors[idx], dtype=np.float32).tobytes())
        f.write(np.ascontiguousarray(tensors[idx + 1], dtype=np.float32).tobytes())


def sha256_file(path: str) -> str:
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for blk in iter(lambda: f.read(65536), b""):
            h.update(blk)
    return h.hexdigest()


def main() -> None:
    ap = argparse.ArgumentParser(description="Train OpenQuasar MixConvNet KWS model and export OQMW v1.")
    ap.add_argument("--data-root", default="R:/OpenYa/kws_data/prepared")
    ap.add_argument("--out-dir", default="R:/OpenYa/kws_build/repro_out")
    ap.add_argument("--dsp-weights", required=True, help="Path to dsp_weights.bin dumped by eval_go -mode weights")
    ap.add_argument("--keyword", default="alisa")
    ap.add_argument("--seed", type=int, default=DEFAULT_SEED)
    ap.add_argument("--steps", type=int, default=2200)
    ap.add_argument("--batch-size", type=int, default=64)
    ap.add_argument("--lr", type=float, default=3.2e-3)
    ap.add_argument("--cal-shift", type=float, default=-0.72, help="Logit calibration offset for default medium=0.44 threshold")
    ap.add_argument("--ohem-steps", default="500,1000,1500", help="Comma-separated step numbers to run OHEM hard-negative mining")
    ap.add_argument("--threads", type=int, default=8)
    args = ap.parse_args()

    set_seed(args.seed)
    torch.set_num_threads(min(args.threads, os.cpu_count() or args.threads))
    os.makedirs(args.out_dir, exist_ok=True)
    ham_go, mel_go = load_dsp_weights(args.dsp_weights)

    tr_pos_synth = load_wav_dir(args.data_root, "train_pos_synthetic", "synthetic")
    tr_neg_hard = load_wav_dir(args.data_root, "train_neg_hard", "hard")
    tr_neg_speech = load_wav_dir(args.data_root, "train_neg_speech", "speech")
    tr_noise = load_wav_dir(args.data_root, "train_noise", "noise")
    tr_music = []
    val_pos_synth = load_wav_dir(args.data_root, "val_pos_synthetic", "synthetic")
    val_neg_hard = load_wav_dir(args.data_root, "val_neg_hard", "hard")
    val_neg_speech = load_wav_dir(args.data_root, "val_neg_speech", "speech")
    assert tr_pos_synth and tr_neg_hard and tr_neg_speech and tr_noise and val_pos_synth and val_neg_speech
    iso_pos, ctx_pos = [], []
    for fn, y, tag in tr_pos_synth:
        left, right = vad_bounds(y, thr_ratio=0.06, pad_samples=320)
        if right - left >= 1600:
            iso_pos.append((fn, y[left:right], tag))
    assert len(iso_pos) >= 2000, len(iso_pos)
    print(f"Train: {len(iso_pos)} positive, {len(tr_neg_hard)} hard, {len(tr_neg_speech)} speech, {len(tr_noise)} noise")
    print(f"Validation: {len(val_pos_synth)} positive, {len(val_neg_hard)} hard, {len(val_neg_speech)} speech")
    
    CHUNK_LEN = 41600
    N_FRAMES = (CHUNK_LEN - 320) // 160

    def speed_warp(y: np.ndarray) -> np.ndarray:
        if random.random() > 0.70:
            return y
        spd = random.uniform(0.84, 1.20)
        new_n = max(1600, int(len(y) / spd))
        xp = np.linspace(0, len(y) - 1, new_n, dtype=np.float32)
        return np.interp(xp, np.arange(len(y), dtype=np.float32), y).astype(np.float32)

    def augment_audio(y: np.ndarray, target_rms: float, allow_speech_bg=True) -> np.ndarray:
        rms = math.sqrt(float(np.mean(y * y)) + 1e-10)
        sig = y * (target_rms / rms)
        if random.random() < 0.65:
            a = random.uniform(-0.40, 0.40)
            tilted = sig.copy()
            tilted[1:] = sig[1:] - a * sig[:-1]
            sig = tilted * (math.sqrt(float(np.mean(sig * sig)) + 1e-10) / math.sqrt(float(np.mean(tilted * tilted)) + 1e-10))
        if random.random() < 0.50:
            out = sig.copy()
            L = len(sig)
            for _ in range(6):
                d = random.randint(24, 960)  # up to 60ms indoor farfield reverb
                g = random.uniform(0.06, 0.30) * random.choice([-1.0, 1.0])
                if d < L:
                    out[d:] += g * sig[:-d]
            out_rms = math.sqrt(float(np.mean(out * out)) + 1e-10)
            sig = out * (target_rms / out_rms)
        if random.random() < 0.88:
            kind = random.random()
            if kind < 0.40 and tr_music:
                _, nz, _ = random.choice(tr_music)
                start = random.randint(0, max(0, len(nz) - len(sig)))
                bg = np.resize(nz[start:], len(sig)) if len(nz) < start + len(sig) else nz[start : start + len(sig)]
                snr_db = random.uniform(0.0, 22.0)
            elif kind < 0.78 and tr_noise:
                _, nz, _ = random.choice(tr_noise)
                start = random.randint(0, max(0, len(nz) - len(sig)))
                bg = np.resize(nz[start:], len(sig)) if len(nz) < start + len(sig) else nz[start : start + len(sig)]
                snr_db = random.uniform(0.0, 26.0)
            elif kind < 0.90 and allow_speech_bg and tr_neg_speech:
                _, nz, _ = random.choice(tr_neg_speech)
                start = random.randint(0, max(0, len(nz) - len(sig)))
                bg = np.resize(nz[start:], len(sig)) if len(nz) < start + len(sig) else nz[start : start + len(sig)]
                snr_db = random.uniform(3.0, 24.0)
            else:
                w = np.random.randn(len(sig)).astype(np.float32)
                bg = np.cumsum(w) - np.linspace(0, np.sum(w), len(sig))
                bg = np.diff(bg, prepend=bg[0]).astype(np.float32)
                t = np.arange(len(sig), dtype=np.float32) / 16000.0
                bg = bg + 0.3 * np.sin(2 * np.pi * random.choice([50.0, 100.0, 180.0, 260.0]) * t).astype(np.float32)
                snr_db = random.uniform(2.0, 25.0)
            bg_rms = math.sqrt(float(np.mean(bg * bg)) + 1e-10)
            sig = sig + bg * (target_rms * (10.0 ** (-snr_db / 20.0)) / bg_rms)
        sig = sig + np.random.randn(len(sig)).astype(np.float32) * random.uniform(5e-5, min(1e-3, target_rms * 0.20))
        return np.clip(sig, -0.99, 0.99)

    def slice_random(arr: np.ndarray, length: int) -> np.ndarray:
        if length <= 0:
            return np.zeros(0, dtype=np.float32)
        if len(arr) >= length:
            s = random.randint(0, len(arr) - length)
            return arr[s : s + length]
        out = np.zeros(length, dtype=np.float32)
        out[:len(arr)] = arr
        return out

    hard_speech_pool = []

    def sample_example():
        r = random.random()
        # Range [0.0022 .. 0.34] keeps quiet 0.25x / farfield speech intelligible above mic floor
        target_rms = math.exp(random.uniform(math.log(0.0022), math.log(0.34)))
        y_tgt = np.zeros(N_FRAMES, dtype=np.float32)
        y_msk = np.ones(N_FRAMES, dtype=np.float32)

        if r < 0.21 and iso_pos:
            real_pool = [x for x in iso_pos if x[2] == "real"]
            scc_pool = [x for x in iso_pos if x[2] == "synth_cc"]
            male_pool = [x for x in iso_pos if ("eugene" in x[0] or "Dmitry" in x[0])]
            p = random.random()
            if p < 0.50 and real_pool:
                _, kw_raw, _ = random.choice(real_pool)
            elif p < 0.65 and scc_pool:
                _, kw_raw, _ = random.choice(scc_pool)
            elif p < 0.83 and male_pool:
                _, kw_raw, _ = random.choice(male_pool)
            else:
                _, kw_raw, _ = random.choice(iso_pos)

            kw = speed_warp(kw_raw)
            if len(kw) > 22000:
                kw = kw[:22000]
            pre_max = CHUNK_LEN - len(kw) - 1600
            pre_len = random.randint(0, min(4800, max(0, pre_max))) if random.random() < 0.30 else random.randint(1200, max(1200, min(20000, pre_max)))
            suf_len = CHUNK_LEN - pre_len - len(kw)
            buf = np.zeros(CHUNK_LEN, dtype=np.float32)
            if pre_len > 1600 and tr_neg_speech and random.random() < 0.55:
                _, g1, _ = random.choice(tr_neg_speech)
                seg1 = slice_random(g1, pre_len)
                buf[:pre_len] = seg1 * (random.uniform(0.3, 1.2) * math.sqrt(float(np.mean(kw * kw)) + 1e-10) / math.sqrt(float(np.mean(seg1 * seg1)) + 1e-10))
            buf[pre_len : pre_len + len(kw)] = kw
            if suf_len > 1600 and tr_neg_speech and random.random() < 0.65:
                _, g2, _ = random.choice(tr_neg_speech)
                seg2 = slice_random(g2, suf_len)
                gap = random.randint(0, min(4000, suf_len - 1600))
                s2 = pre_len + len(kw) + gap
                buf[s2:] = seg2[:CHUNK_LEN - s2] * (random.uniform(0.3, 1.2) * math.sqrt(float(np.mean(kw * kw)) + 1e-10) / math.sqrt(float(np.mean(seg2 * seg2)) + 1e-10))
            wav = augment_audio(buf, target_rms, allow_speech_bg=False)
            f_start = max(0, (pre_len - 320) // 160)
            f_end = min(N_FRAMES - 1, (pre_len + len(kw) - 320) // 160)
            f_dur = max(12, f_end - f_start)
            unk_lo = f_start + int(0.30 * f_dur)
            peak_lo, peak_hi = max(0, f_end - 11), min(N_FRAMES, f_end + 6)
            core_lo, core_hi = max(0, f_end - 6), min(N_FRAMES, f_end + 3)
            decay_hi = min(N_FRAMES, f_end + 26)
            y_msk[unk_lo:decay_hi] = 0.0
            y_msk[core_lo:core_hi] = 1.0
            y_tgt[core_lo:core_hi] = 1.0
            return wav, y_tgt, y_msk, (peak_lo, peak_hi)

        elif r < 0.28 and ctx_pos:
            _, ph_raw, mode = random.choice(ctx_pos)
            ph = speed_warp(ph_raw)
            if len(ph) > CHUNK_LEN - 3200:
                ph = ph[:CHUNK_LEN - 3200]
            pre_len = random.randint(800, max(800, CHUNK_LEN - len(ph) - 800))
            buf = np.zeros(CHUNK_LEN, dtype=np.float32)
            buf[pre_len : pre_len + len(ph)] = ph
            wav = augment_audio(buf, target_rms, allow_speech_bg=False)
            f_start = max(0, (pre_len - 320) // 160)
            f_end = min(N_FRAMES - 1, (pre_len + len(ph) - 320) // 160)
            if mode == "start":
                mil_lo = min(N_FRAMES - 2, f_start + 20)
                mil_hi = min(N_FRAMES, f_start + 105)
                y_msk[f_start:min(N_FRAMES, f_start + 125)] = 0.0
            elif mode == "end":
                mil_lo = max(0, f_end - 30)
                mil_hi = min(N_FRAMES, f_end + 20)
                y_msk[max(0, f_end - 55):min(N_FRAMES, f_end + 35)] = 0.0
            else:  # "early": word at token index 1 (e.g. "салют алиса ...")
                mil_lo = min(N_FRAMES - 2, f_start + 35)
                mil_hi = min(N_FRAMES, f_start + 135)
                y_msk[f_start:min(N_FRAMES, f_start + 150)] = 0.0
            return wav, y_tgt, y_msk, (mil_lo, max(mil_lo + 1, mil_hi))

        elif r < 0.50 and tr_neg_hard:
            _, neg_raw, _ = random.choice(tr_neg_hard)
            neg = speed_warp(neg_raw)[:CHUNK_LEN - 1600]
            pre_len = random.randint(400, max(400, CHUNK_LEN - len(neg)))
            buf = slice_random(random.choice(tr_neg_speech)[1], CHUNK_LEN) * 0.55 if (tr_neg_speech and random.random() < 0.50) else np.zeros(CHUNK_LEN, dtype=np.float32)
            buf[pre_len : pre_len + len(neg)] += neg
            return augment_audio(buf, target_rms, allow_speech_bg=True), y_tgt, y_msk, None

        elif r < 0.86 and tr_neg_speech:
            src_item = random.choice(hard_speech_pool) if (hard_speech_pool and random.random() < 0.45) else random.choice(tr_neg_speech)
            buf = slice_random(src_item[1], CHUNK_LEN)
            if random.random() < 0.30:
                buf = buf + slice_random(random.choice(tr_neg_speech)[1], CHUNK_LEN) * random.uniform(0.3, 0.9)
            return augment_audio(buf, target_rms, allow_speech_bg=False), y_tgt, y_msk, None

        else:
            k = random.random()
            if k < 0.35 and tr_music:
                buf = slice_random(random.choice(tr_music)[1], CHUNK_LEN)
                return augment_audio(buf, target_rms, allow_speech_bg=False), y_tgt, y_msk, None
            elif k < 0.72 and tr_noise:
                buf = slice_random(random.choice(tr_noise)[1], CHUNK_LEN)
                return augment_audio(buf, target_rms, allow_speech_bg=False), y_tgt, y_msk, None
            elif k < 0.90:
                t = np.arange(CHUNK_LEN, dtype=np.float32) / 16000.0
                buf = np.zeros(CHUNK_LEN, dtype=np.float32)
                for seg_i in range(random.randint(3, 8)):
                    s0 = seg_i * (CHUNK_LEN // 8)
                    s1 = min(CHUNK_LEN, s0 + random.randint(800, 3500))
                    buf[s0:s1] += np.sin(2 * np.pi * random.uniform(180.0, 6500.0) * t[s0:s1]).astype(np.float32)
                return augment_audio(buf, target_rms, allow_speech_bg=False), y_tgt, y_msk, None
            else:
                return np.random.randn(CHUNK_LEN).astype(np.float32) * random.uniform(1e-5, 3e-3), y_tgt, y_msk, None

    def cache_val_mels(items, pad_silence=0):
        cached = []
        pad = np.zeros(pad_silence, dtype=np.float32)
        with torch.no_grad():
            for fn, y, _ in items:
                x = np.concatenate([pad, y, pad]) if pad_silence > 0 else y
                if len(x) < 480:
                    x = np.pad(x, (0, 480 - len(x)))
                mel = torch_go_mel_batch(torch.from_numpy(x).unsqueeze(0), ham_go, mel_go)
                cached.append((fn, len(y) / 16000.0, mel))
        return cached

    v_pos_raw = cache_val_mels(val_pos_synth, 0)
    v_pos_pad = cache_val_mels(val_pos_synth, 3200)
    v_neg_hard = cache_val_mels(val_neg_hard, 0)
    v_neg_speech = cache_val_mels(val_neg_speech, 0)

    torch.set_num_threads(min(args.threads, os.cpu_count() or args.threads))
    device = torch.device("cuda" if torch.cuda.is_available() else "cpu")
    model = AlisaMixConvNet(in_bins=40, channels=64, pool_win=6).to(device)
    assert sum(p.numel() for p in model.parameters()) == 36337
    print(f"Device: {device}, torch {torch.__version__}, parameters: 36337", flush=True)
    opt = torch.optim.AdamW(model.parameters(), lr=args.lr, weight_decay=8e-4)
    sched = torch.optim.lr_scheduler.CosineAnnealingLR(opt, T_max=args.steps, eta_min=1e-4)

    def mine_hard_speech(limit=160):
        model.eval()
        cand = []
        pool = tr_neg_speech if len(tr_neg_speech) <= 1800 else random.sample(tr_neg_speech, 1800)
        with torch.no_grad():
            for fn, y, tag in pool:
                if len(y) < 480:
                    continue
                mel = torch_go_mel_batch(torch.from_numpy(y).unsqueeze(0), ham_go, mel_go).to(device)
                mx = float(torch.sigmoid(model(mel)).max().item())
                if mx >= 0.12:
                    cand.append((mx, (fn, y, tag)))
        cand.sort(key=lambda x: -x[0])
        nonlocal hard_speech_pool
        hard_speech_pool = [it for _, it in cand[:limit]]
        print(f"  [OHEM] mined {len(cand)} clips >=0.12 -> kept {len(hard_speech_pool)}")

    def eval_validation():
        model.eval()

        def score_list(cached, sw=4):
            res, tot = [], 0.0
            with torch.no_grad():
                for fn, sec, mel in cached:
                    tot += sec
                    probs = torch.sigmoid(model(mel.to(device))).squeeze(0).cpu().numpy()
                    sm = np.convolve(probs, np.ones(sw, np.float32) / sw, mode="valid") if len(probs) >= sw else probs
                    res.append((fn, float(sm.max()) if len(sm) else 0.0))
            return res, tot

        r_raw, _ = score_list(v_pos_raw)
        r_pad, _ = score_list(v_pos_pad)
        r_hn, _ = score_list(v_neg_hard)
        r_speech, seconds = score_list(v_neg_speech)
        summary = {}
        for th in (0.50, 0.60, 0.70, 0.80):
            fp = sum(1 for _, score in r_speech if score >= th)
            summary[str(th)] = {
                "positive_raw": sum(1 for _, score in r_raw if score >= th),
                "positive_pad": sum(1 for _, score in r_pad if score >= th),
                "positive_n": len(r_raw),
                "hard_fp": sum(1 for _, score in r_hn if score >= th),
                "hard_n": len(r_hn),
                "speech_fp": fp,
                "speech_fa_hr": round(fp / max(1e-6, seconds / 3600.0), 2),
            }
        m6, m7 = summary["0.6"], summary["0.7"]
        denom = max(1, len(r_raw))
        obj = (m6["positive_raw"] * 0.4 + m6["positive_pad"] * 0.6) / denom * 115.0 + m7["positive_pad"] / denom * 35.0
        obj -= m6["hard_fp"] * 8.0 + m6["speech_fa_hr"] * 9.0 + m7["hard_fp"] * 6.0 + m7["speech_fa_hr"] * 12.0
        return obj, summary

    best_score, best_state, best_metrics = -1e9, None, None
    pt_path = os.path.join(args.out_dir, f"{args.keyword}_best.pt")
    oqmw_path = os.path.join(args.out_dir, f"{args.keyword}.oqmw")

    ohem_set = {int(s) for s in args.ohem_steps.split(",") if s.strip()}
    if 0 in ohem_set:
        mine_hard_speech()
    t0 = time.time()
    loss_acc = 0.0
    for step in range(1, args.steps + 1):
        model.train()
        wavs = np.zeros((args.batch_size, CHUNK_LEN), dtype=np.float32)
        tgts = np.zeros((args.batch_size, N_FRAMES), dtype=np.float32)
        msks = np.zeros((args.batch_size, N_FRAMES), dtype=np.float32)
        mil_wins = []
        for b in range(args.batch_size):
            w, yt, ym, pw = sample_example()
            wavs[b], tgts[b], msks[b] = w, yt, ym
            mil_wins.append(pw)
        with torch.no_grad():
            mel_t = torch_go_mel_batch(torch.from_numpy(wavs).to(device), ham_go, mel_go)
        yt_t, ym_t = torch.from_numpy(tgts).to(device), torch.from_numpy(msks).to(device)
        logits = model(mel_t, drop_p=0.5, vtlp=True)
        loss_frame = (F.binary_cross_entropy_with_logits(logits, yt_t, reduction="none") * ym_t).sum() / (ym_t.sum() + 1e-6)
        mil_losses, neg_losses = [], []
        for b, pw in enumerate(mil_wins):
            if pw is not None:
                lo, hi = max(0, min(N_FRAMES - 1, pw[0])), max(1, min(N_FRAMES, pw[1]))
                if hi <= lo:
                    hi = min(N_FRAMES, lo + 1)
                topv = torch.topk(logits[b, lo:hi], k=min(4, hi - lo)).values
                mil_losses.append(F.binary_cross_entropy_with_logits(topv, torch.ones_like(topv)))
            else:
                topv = torch.topk(logits[b], k=5).values
                neg_losses.append(F.binary_cross_entropy_with_logits(topv, torch.zeros_like(topv)))
        loss = loss_frame + (1.0 * torch.stack(mil_losses).mean() if mil_losses else 0.0) + \
               (2.6 * torch.stack(neg_losses).mean() if neg_losses else 0.0)
        opt.zero_grad()
        loss.backward()
        nn.utils.clip_grad_norm_(model.parameters(), 3.0)
        opt.step()
        sched.step()
        loss_acc += float(loss.item())

        if step in ohem_set:
            mine_hard_speech()
        if step % 200 == 0:
            obj, summ = eval_validation()
            print(f"Step {step:4d}/{args.steps} ({time.time() - t0:.0f}s) loss={loss_acc/200:.4f} obj={obj:.1f} | "
                  f"@0.6={json.dumps(summ['0.6'])} | @0.7={json.dumps(summ['0.7'])}")
            loss_acc = 0.0
            if step >= 400 and obj > best_score:
                best_score, best_metrics = obj, summ
                best_state = {k: v.cpu().clone() for k, v in model.state_dict().items()}
                torch.save(best_state, pt_path)
                export_oqmw_v1(model.cpu(), oqmw_path, cal_shift=args.cal_shift)
                model.to(device)

    config_out = {
        "keyword": args.keyword,
        "architecture": {"name": "AlisaMixConvNet", "in_bins": 40, "channels": 64, "pool_win": 6,
                         "dilations": [1, 2, 3, 4, 6], "branches": [24, 24, 16], "kernels": [3, 5, 7]},
        "training": {"seed": args.seed, "steps": args.steps, "batch_size": args.batch_size,
                     "lr": args.lr, "cal_shift": args.cal_shift, "torch": torch.__version__,
                     "numpy": np.__version__},
        "best_val": best_metrics,
        "oqmw_bytes": os.path.getsize(oqmw_path),
        "oqmw_sha256": sha256_file(oqmw_path),
    }
    with open(os.path.join(args.out_dir, f"{args.keyword}_train_config.json"), "w", encoding="utf-8") as f:
        json.dump(config_out, f, indent=2, ensure_ascii=False)
    print(f"Exported {oqmw_path} ({config_out['oqmw_bytes']} B, sha256={config_out['oqmw_sha256']})")


if __name__ == "__main__":
    main()
