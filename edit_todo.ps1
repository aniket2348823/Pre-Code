param($todoPath)
$content = Get-Content $todoPath
$content = $content -replace "^pick 6ac0b6c", "edit 6ac0b6c"
Set-Content $todoPath $content