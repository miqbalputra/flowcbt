export function revokeObjectUrls(urls: Iterable<string>, revoke: (url: string) => void): void {
  for (const url of urls) revoke(url)
}

/** Registry kecil agar setiap object URL memiliki satu owner dan cleanup idempoten. */
export class ObjectUrlRegistry {
  private urls = new Set<string>()
  private createURL: (blob: Blob) => string
  private revokeURL: (url: string) => void

  constructor(
    createURL?: (blob: Blob) => string,
    revokeURL?: (url: string) => void,
  ) {
    this.createURL = createURL ?? (blob => URL.createObjectURL(blob))
    this.revokeURL = revokeURL ?? (url => URL.revokeObjectURL(url))
  }

  open(blob: Blob): string {
    const url = this.createURL(blob)
    this.urls.add(url)
    return url
  }

  revoke(url: string): void {
    if (!this.urls.has(url)) return
    this.revokeURL(url)
    this.urls.delete(url)
  }

  clear(): void {
    revokeObjectUrls(this.urls, this.revokeURL)
    this.urls.clear()
  }

  get size(): number {
    return this.urls.size
  }
}
