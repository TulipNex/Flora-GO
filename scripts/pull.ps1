# pull.ps1 — tarik update source code wabot-go dari GitHub (alur laptop <-> VPS)
# Jalankan dari root project:  .\scripts\pull.ps1
#
#   .\scripts\pull.ps1                 # pull pintar: ff kalau bisa, rebase kalau riwayat bercabang
#   .\scripts\pull.ps1 -Stash          # perubahan lokal di-stash, pull, lalu dikembalikan
#   .\scripts\pull.ps1 -DryRun         # fetch + tampilkan commit masuk/keluar, HEAD tidak diubah
#   .\scripts\pull.ps1 -Verify         # setelah pull sukses: go build ./... + go vet ./...
#   .\scripts\pull.ps1 -Merge          # divergen: pakai merge commit (bukan rebase)
#   .\scripts\pull.ps1 -FfOnly         # divergen: batal, jangan ubah riwayat
#   .\scripts\pull.ps1 -Abort          # batalkan rebase/merge yang tertinggal
#   .\scripts\pull.ps1 -Remote origin -Branch main
#
# Alur dua mesin (laptop + VPS sama-sama push ke main) berarti pull tidak selalu
# bisa fast-forward. Script memilih satu jalur berdasarkan perbandingan HEAD vs
# remote, dan TIDAK pernah melakukan reset/checkout paksa:
#   HEAD == remote            -> sudah paling baru
#   HEAD ketinggalan          -> merge --ff-only (tanpa commit baru)
#   HEAD lebih maju           -> tidak menarik apa pun, ingatkan push
#   riwayat bercabang         -> rebase (default), atau -Merge / -FfOnly
#
# Konflik: script berhenti tanpa commit/reset paksa; stash hanya dikembalikan
# bila tidak ada rebase/merge yang masih berjalan. Konflik yang HANYA di VERSION
# (kedua mesin auto-bump CalVer) diselesaikan otomatis: nomor lebih tinggi menang.
param(
    [string]$Remote = "origin",
    [string]$Branch = "",
    [switch]$Stash,
    [switch]$Merge,
    [switch]$FfOnly,
    [switch]$DryRun,
    [switch]$Abort,
    [switch]$Verify
)

$ErrorActionPreference = "Stop"

# Root proyek = folder induk scripts/. Git harus dijalankan dari root repo,
# jadi arahkan ke sana walau script dipanggil lewat path scripts\pull.ps1.
$Root = Split-Path -Parent $PSScriptRoot
Set-Location -LiteralPath $Root

function Write-Step { param([string]$Text) Write-Host "== $Text ==" -ForegroundColor Cyan }
function Write-Ok   { param([string]$Text) Write-Host "OK: $Text" -ForegroundColor Green }
function Write-Note { param([string]$Text) Write-Host $Text -ForegroundColor Yellow }
function Write-Bad  { param([string]$Text) Write-Host $Text -ForegroundColor Red }

# Semua git lewat sini supaya exit code selalu diperiksa — alasan yang sama
# dengan push.ps1: jangan pernah melapor "selesai" padahal perintah gagal.
function Invoke-Git {
    param([string[]]$GitArgs)
    & git @GitArgs
    if ($LASTEXITCODE -ne 0) { throw "Perintah gagal: git $($GitArgs -join ' ')" }
}

function Get-GitText {
    param([string[]]$GitArgs)
    $out = & git @GitArgs
    if ($LASTEXITCODE -ne 0) { throw "Perintah gagal: git $($GitArgs -join ' ')" }
    return (($out | Out-String).Trim())
}

# Untuk perintah yang gagal-nya adalah jawaban sah (rev-parse --verify, merge-base).
function Test-GitOk {
    param([string[]]$GitArgs)
    & git @GitArgs *> $null
    return ($LASTEXITCODE -eq 0)
}

function ConvertFrom-CalVer {
    param([string]$Text)
    $t = ("$Text" -replace '\s', '')
    if ($t -match '^v?(\d+)\.(\d+)\.(\d+)$') {
        return @([int]$Matches[1], [int]$Matches[2], [int]$Matches[3])
    }
    return $null
}

# 0 = sama, +/-1 = lebih besar/kecil, $null = tidak bisa dibandingkan (format
# asing) sehingga konflik TIDAK boleh diselesaikan otomatis.
function Compare-CalVer {
    param([string]$A, [string]$B)
    $pa = ConvertFrom-CalVer $A
    $pb = ConvertFrom-CalVer $B
    if ($null -eq $pa -or $null -eq $pb) { return $null }
    for ($i = 0; $i -lt 3; $i++) {
        if ($pa[$i] -ne $pb[$i]) { return [Math]::Sign([long]$pa[$i] - [long]$pb[$i]) }
    }
    return 0
}

# Konflik di VERSION saja (dua mesin sama-sama auto-bump) -> ambil nomor lebih
# tinggi, git add, lalu lanjutkan rebase/merge. Selain VERSION: serahkan ke user.
# Stage 2 = sisi dasar (remote), stage 3 = commit lokal yang sedang dipasang.
function Resolve-VersionOnlyConflicts {
    param([bool]$UsingRebase)

    for ($i = 0; $i -lt 20; $i++) {
        $unmerged = @(& git diff --name-only --diff-filter=U)
        if ($LASTEXITCODE -ne 0) { return $false }
        if ($unmerged.Count -eq 0) { return $true }
        if ($unmerged.Count -ne 1 -or $unmerged[0] -ne "VERSION") { return $false }

        try {
            $base   = Get-GitText -GitArgs @("show", ":2:VERSION")
            $commit = Get-GitText -GitArgs @("show", ":3:VERSION")
        } catch { return $false }

        $cmp = Compare-CalVer $base $commit
        if ($null -eq $cmp -or $cmp -eq 0) {
            Write-Note "Konflik VERSION tidak bisa diputuskan otomatis (dasar '$base', commit '$commit')."
            return $false
        }
        $winner = if ($cmp -gt 0) { $base } else { $commit }
        Set-Content -Path "VERSION" -Value "$winner" -Encoding Ascii
        Invoke-Git -GitArgs @("add", "VERSION")
        Write-Note "Konflik VERSION diselesaikan otomatis -> $winner (dasar '$base', commit '$commit')"

        # GIT_EDITOR=true: jangan buka editor saat rebase --continue.
        $env:GIT_EDITOR = "true"
        if ($UsingRebase) { & git rebase --continue } else { & git commit --no-edit }
        if ($LASTEXITCODE -ne 0) { return $false }
    }
    return $false
}

$stashed    = $false
$rebaseMode = $false
$conflict   = $false
$code       = 0
$gitDir     = ""

# ---------- -Abort: bereskan rebase/merge tertinggal LALU BERHENTI ----------
# Sengaja tidak dilanjutkan dengan pull: konflik yang sama akan muncul lagi
# seketika, jadi langkah "batalkan" harus jelas terpisah dari "tarik".
if ($Abort) {
    try {
        if (-not (Test-GitOk -GitArgs @("rev-parse", "--git-dir"))) { throw "Bukan repository git: $Root" }
        $abortDir = Get-GitText -GitArgs @("rev-parse", "--git-dir")
        if ((Test-Path (Join-Path $abortDir "rebase-merge")) -or (Test-Path (Join-Path $abortDir "rebase-apply"))) {
            Invoke-Git -GitArgs @("rebase", "--abort")
            Write-Ok "Rebase yang tertinggal dibatalkan."
        } elseif (Test-Path (Join-Path $abortDir "MERGE_HEAD")) {
            Invoke-Git -GitArgs @("merge", "--abort")
            Write-Ok "Merge yang tertinggal dibatalkan."
        } else {
            Write-Note "Tidak ada rebase/merge yang berjalan. Tidak ada yang dibatalkan."
        }
        Write-Note "Kalau masih ada perubahan yang belum di-commit, simpan dulu: .\scripts\pull.ps1 -Stash"
        exit 0
    } catch {
        Write-Bad $_.Exception.Message
        exit 1
    }
}

try {
    if (-not (Test-GitOk -GitArgs @("rev-parse", "--git-dir"))) { throw "Bukan repository git: $Root" }
    $gitDir = Get-GitText -GitArgs @("rev-parse", "--git-dir")

    $mergeHead   = Join-Path $gitDir "MERGE_HEAD"
    $rebaseMerge = Join-Path $gitDir "rebase-merge"
    $rebaseApply = Join-Path $gitDir "rebase-apply"
    $inProgress  = (Test-Path $rebaseMerge) -or (Test-Path $rebaseApply) -or (Test-Path $mergeHead)

    if (-not $Branch) { $Branch = Get-GitText -GitArgs @("rev-parse", "--abbrev-ref", "HEAD") }
    if ($Branch -eq "HEAD") {
        throw "Sedang detach HEAD. Tentukan branch: .\scripts\pull.ps1 -Branch main"
    }

    $upstream = "$Remote/$Branch"
    if (-not (Test-GitOk -GitArgs @("rev-parse", "--verify", "--quiet", $upstream))) {
        throw "Remote branch '$upstream' tidak dikenal. Jalankan dulu: git fetch $Remote"
    }

    if ($inProgress) {
        throw "Masih ada rebase/merge yang belum selesai. Selesaikan manual, atau jalankan: .\scripts\pull.ps1 -Abort"
    }

    Write-Step "Status"
    git status --short --branch

    # Worktree kotor: jangan pull di atas perubahan yang belum di-commit.
    $dirty = @(& git status --porcelain)
    if ($LASTEXITCODE -ne 0) { throw "git status gagal." }
    if ($dirty.Count -gt 0) {
        if (-not $Stash) {
            throw "Ada perubahan lokal yang belum di-commit. Commit dulu, atau jalankan ulang dengan -Stash."
        }
        Write-Step "Stash perubahan lokal"
        Invoke-Git -GitArgs @("stash", "push", "--include-untracked", "-m", "pull.ps1 autostash $(Get-Date -Format 'yyyy-MM-dd HH:mm:ss')")
        $stashed = $true
    }

    Write-Step "Fetch $Remote"
    Invoke-Git -GitArgs @("fetch", "--prune", $Remote)

    $before = Get-GitText -GitArgs @("rev-parse", "HEAD")
    $upSha  = Get-GitText -GitArgs @("rev-parse", $upstream)

    if ($DryRun) {
        Write-Step "Commit yang akan masuk"
        $incoming = @(& git log --oneline "HEAD..$upstream")
        if ($incoming.Count -gt 0) { $incoming | ForEach-Object { Write-Host "  $_" } }
        else { Write-Note "Tidak ada commit baru dari remote." }

        Write-Step "Commit lokal yang belum di-push"
        $outgoing = @(& git log --oneline "$upstream..HEAD")
        if ($outgoing.Count -gt 0) { $outgoing | ForEach-Object { Write-Host "  $_" } }
        else { Write-Note "Tidak ada commit lokal yang tertinggal." }

        Write-Note "(dry-run: HEAD tidak diubah)"
    } else {
        if ($before -eq $upSha) {
            Write-Ok "Sudah paling baru ($($before.Substring(0, 7)))."
        } elseif (Test-GitOk -GitArgs @("merge-base", "--is-ancestor", $before, $upstream)) {
            # Hanya ketinggalan: fast-forward, tanpa commit baru.
            Write-Step "Fast-forward ke $upstream"
            Invoke-Git -GitArgs @("merge", "--ff-only", $upstream)
        } elseif (Test-GitOk -GitArgs @("merge-base", "--is-ancestor", $upstream, $before)) {
            $n = Get-GitText -GitArgs @("rev-list", "--count", "$upstream..HEAD")
            Write-Note "Tidak ada yang perlu ditarik. Laptop lebih maju $n commit - push dulu: .\scripts\push.ps1"
        } else {
            # Riwayat bercabang: laptop punya commit yang belum di-push, remote maju.
            if ($FfOnly) {
                throw "Riwayat lokal berbeda dari remote. Jalankan ulang tanpa -FfOnly (rebase otomatis), atau dengan -Merge."
            }
            if ($Merge) {
                Write-Step "Merge $upstream (merge commit)"
                & git merge --no-edit $upstream
            } else {
                $rebaseMode = $true
                Write-Step "Rebase commit lokal di atas $upstream"
                & git rebase $upstream
            }
            if ($LASTEXITCODE -ne 0) {
                if (Resolve-VersionOnlyConflicts -UsingRebase $rebaseMode) {
                    Write-Ok "Konflik hanya di VERSION dan sudah diselesaikan otomatis."
                } else {
                    $conflict = $true
                    throw "Pull berhenti: konflik harus diselesaikan manual."
                }
            }
        }

        $after = Get-GitText -GitArgs @("rev-parse", "HEAD")
        Write-Step "Ringkasan"
        if ($before -eq $after) {
            Write-Ok "HEAD tidak berubah ($($after.Substring(0, 7)))."
        } else {
            Write-Ok "Update masuk: $($before.Substring(0, 7)) -> $($after.Substring(0, 7))"
            git log --oneline "$before..$after"
            git diff --stat "$before" "$after"
        }

        # Setelah rebase, commit lokal punya hash baru -> harus di-push ulang.
        $ahead = @(& git log --oneline "$upstream..HEAD")
        if ($ahead.Count -gt 0) {
            Write-Note "Ada $($ahead.Count) commit lokal di atas remote - kirim dengan .\scripts\push.ps1"
        }

        if ($Verify) {
            Write-Step "Verifikasi (go build + go vet)"
            & go build ./...
            if ($LASTEXITCODE -ne 0) { throw "go build ./... gagal setelah pull." }
            & go vet ./...
            if ($LASTEXITCODE -ne 0) { throw "go vet ./... gagal setelah pull." }
            Write-Ok "Build + vet bersih."
        }
    }
} catch {
    Write-Bad $_.Exception.Message
    if ($conflict) {
        Write-Note "File konflik:"
        @(& git diff --name-only --diff-filter=U) | ForEach-Object { Write-Host "  $_" -ForegroundColor Red }
        if ($rebaseMode) {
            Write-Note "Selesaikan manual lalu 'git rebase --continue', atau batalkan: .\scripts\pull.ps1 -Abort"
        } else {
            Write-Note "Selesaikan manual lalu 'git commit --no-edit', atau batalkan: .\scripts\pull.ps1 -Abort"
        }
    }
    $code = 1
} finally {
    if ($gitDir) {
        $stillGoing = (Test-Path (Join-Path $gitDir "rebase-merge")) -or (Test-Path (Join-Path $gitDir "rebase-apply")) -or (Test-Path (Join-Path $gitDir "MERGE_HEAD"))
    } else {
        $stillGoing = $false
    }

    if ($stashed) {
        if ($stillGoing) {
            Write-Note "Stash TIDAK dikembalikan karena rebase/merge masih berjalan."
            Write-Note "Setelah selesai, pulihkan manual: git stash pop"
            $code = 1
        } else {
            Write-Step "Mengembalikan perubahan lokal (git stash pop)"
            & git stash pop
            if ($LASTEXITCODE -ne 0) {
                Write-Bad "Gagal mengembalikan stash (kemungkinan konflik). Perubahan aman - cek: git stash list"
                $code = 1
            } else {
                Write-Ok "Perubahan lokal dikembalikan."
            }
        }
    }
}

exit $code
