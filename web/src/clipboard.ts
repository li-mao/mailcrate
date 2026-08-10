// copyText writes text to the clipboard, preferring the async Clipboard API
// and falling back to a hidden textarea for insecure contexts (plain HTTP on
// a LAN address), where navigator.clipboard is unavailable.
export async function copyText(text: string): Promise<void> {
  if (navigator.clipboard?.writeText) {
    await navigator.clipboard.writeText(text)
    return
  }
  const textarea = document.createElement('textarea')
  textarea.value = text
  textarea.setAttribute('readonly', '')
  textarea.style.position = 'fixed'
  textarea.style.top = '0'
  textarea.style.opacity = '0'
  document.body.appendChild(textarea)
  textarea.select()
  let ok = false
  try {
    ok = document.execCommand('copy')
  } finally {
    textarea.remove()
  }
  if (!ok) {
    throw new Error('copy failed')
  }
}
