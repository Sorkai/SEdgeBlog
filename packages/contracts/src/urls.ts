/** Public URLs must be usable HTTP(S) addresses without embedded credentials. */
export function isPublicHttpUrl(value: string): boolean {
  if (!/^https?:\/\//i.test(value) || /[\u0000-\u0020\u007f\\]/.test(value))
    return false;
  try {
    const url = new URL(value);
    // WHATWG accepts a bare `xn--` label, but it is not decodable punycode and
    // the Go core rejects it. Keep both implementations on the same answer.
    if (url.hostname.split('.').some((label) => label.toLowerCase() === 'xn--'))
      return false;
    return (
      ['http:', 'https:'].includes(url.protocol) &&
      !!url.hostname &&
      !url.username &&
      !url.password
    );
  } catch {
    return false;
  }
}
