# Draws the Store and Start menu images of the Kite package from the Kite mark
# (the same shape as the dashboard's logo), into Assets\. Run it again only
# when the mark changes; the images are kept in the repository.
#   powershell -File scripts\packaging\msix\assets.ps1
$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Drawing
$out = Join-Path $PSScriptRoot 'Assets'
New-Item -ItemType Directory -Force $out | Out-Null

# viewBox 0 0 100 105: the face, and the same shape 5 lower as its edge
$mark = 'M50 7C68 7 68 4 80 4C88.8 4 96 11.2 96 20C96 32 93 32 93 50C93 68 96 68 96 80C96 88.8 88.8 96 80 96C68 96 68 93 50 93C32 93 32 96 20 96C11.2 96 4 88.8 4 80C4 68 7 68 7 50C7 32 4 32 4 20C4 11.2 11.2 4 20 4C32 4 32 7 50 7Z'
$nums = [regex]::Matches($mark, '-?[\d.]+') | ForEach-Object { [double]$_.Value }

function New-MarkPath([double]$x0, [double]$y0, [double]$s, [double]$dy) {
    $gp = New-Object System.Drawing.Drawing2D.GraphicsPath
    $pt = { param($i) New-Object System.Drawing.PointF(($x0 + $nums[$i] * $s), ($y0 + ($nums[$i + 1] + $dy) * $s)) }
    $cur = & $pt 0
    for ($i = 2; $i + 5 -lt $nums.Count; $i += 6) {
        $next = & $pt ($i + 4)
        $gp.AddBezier($cur, (& $pt $i), (& $pt ($i + 2)), $next)
        $cur = $next
    }
    $gp.CloseFigure()
    $gp
}

function New-Pill([double]$x, [double]$y, [double]$w, [double]$h) {
    $gp = New-Object System.Drawing.Drawing2D.GraphicsPath
    $gp.AddArc($x, $y, $w, $w, 180, 180)
    $gp.AddArc($x, $y + $h - $w, $w, $w, 0, 180)
    $gp.CloseFigure()
    $gp
}

# Save-Mark draws the mark centred on a transparent w x h image, its height
# frac of the shorter side.
function Save-Mark([string]$name, [int]$w, [int]$h, [double]$frac) {
    $bmp = New-Object System.Drawing.Bitmap($w, $h, [System.Drawing.Imaging.PixelFormat]::Format32bppArgb)
    $g = [System.Drawing.Graphics]::FromImage($bmp)
    $g.SmoothingMode = 'AntiAlias'
    $g.PixelOffsetMode = 'HighQuality'
    $g.Clear([System.Drawing.Color]::Transparent)
    $s = [Math]::Min($w, $h) * $frac / 105
    $x0 = ($w - 100 * $s) / 2
    $y0 = ($h - 105 * $s) / 2
    $edge = New-Object System.Drawing.SolidBrush([System.Drawing.ColorTranslator]::FromHtml('#0a63d6'))
    $face = New-Object System.Drawing.SolidBrush([System.Drawing.ColorTranslator]::FromHtml('#1f8fff'))
    $g.FillPath($edge, (New-MarkPath $x0 $y0 $s 5))
    $g.FillPath($face, (New-MarkPath $x0 $y0 $s 0))
    $g.FillPath([System.Drawing.Brushes]::White, (New-Pill ($x0 + 42 * $s) ($y0 + 32.5 * $s) (12 * $s) (27 * $s)))
    $g.FillPath([System.Drawing.Brushes]::White, (New-Pill ($x0 + 62 * $s) ($y0 + 32.5 * $s) (12 * $s) (27 * $s)))
    $g.Dispose()
    $bmp.Save((Join-Path $out "$name.png"), [System.Drawing.Imaging.ImageFormat]::Png)
    $bmp.Dispose()
}

foreach ($scale in 100, 200, 400) {
    $k = $scale / 100
    Save-Mark "Square150x150Logo.scale-$scale" (150 * $k) (150 * $k) 0.5
    Save-Mark "Wide310x150Logo.scale-$scale" (310 * $k) (150 * $k) 0.5
    Save-Mark "SmallTile.scale-$scale" (71 * $k) (71 * $k) 0.56
    Save-Mark "LargeTile.scale-$scale" (310 * $k) (310 * $k) 0.46
    Save-Mark "Square44x44Logo.scale-$scale" (44 * $k) (44 * $k) 0.84
    Save-Mark "StoreLogo.scale-$scale" (50 * $k) (50 * $k) 0.92
}
# taskbar, Start list and file icons, drawn without a tile behind them
foreach ($t in 16, 20, 24, 30, 32, 36, 40, 48, 60, 64, 72, 80, 96, 256) {
    foreach ($q in "targetsize-$t", "targetsize-${t}_altform-unplated", "altform-lightunplated_targetsize-$t") {
        Save-Mark "Square44x44Logo.$q" $t $t 0.94
    }
}
"wrote $((Get-ChildItem $out -Filter *.png).Count) images to $out"
