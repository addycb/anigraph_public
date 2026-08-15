import DOMPurify from 'dompurify'

/**
 * Shared HTML sanitization composable for AniList descriptions and Wikipedia content.
 * Used across anime, staff, and studio pages.
 */
export const useSanitizeHtml = () => {
  /**
   * Sanitize AniList HTML descriptions (anime descriptions).
   * Allows only basic formatting tags.
   */
  const sanitizeDescription = (desc: string) => {
    return DOMPurify.sanitize(desc, {
      ALLOWED_TAGS: ['br', 'i', 'b', 'em', 'strong', 'p'],
      ALLOWED_ATTR: [],
      KEEP_CONTENT: true,
    })
  }

  /**
   * Convert AniList markdown-style bio text to sanitized HTML.
   * AniList staff bios use: __bold__, [text](url), *italic*, ''italic'', - list items, newlines
   */
  const sanitizeBio = (bio: string) => {
    let html = bio

    // Strip Wikipedia "translate from Japanese" notice boilerplate that sometimes
    // appears in AniList bios copied from Wikipedia
    html = html.replace(
      /[Yy]ou can help expand this article with text translated from the corresponding article in Japanese\.[\s\S]*?For more guidance, see Wikipedia:Translation\./g,
      '',
    )

    // Convert __text__ on its own line to <h4> (section heading),
    // otherwise to <strong> (inline bold)
    html = html.replace(/(^|\n)__([^_]+?)__(\n|$)/g, '$1<h4>$2</h4>$3')
    html = html.replace(/__([^_]+?)__/g, '<strong>$1</strong>')

    // Convert *text* to <em>text</em> (but not ** which would be bold in some markdown)
    html = html.replace(/(?<!\*)\*(?!\*)([^*]+?)(?<!\*)\*(?!\*)/g, '<em>$1</em>')

    // Convert ''text'' to <em>text</em> (wiki-style italics)
    html = html.replace(/''([^']+?)''/g, '<em>$1</em>')

    // Convert [text](url) to <a href="url">text</a>
    html = html.replace(/\[([^\]]+?)\]\(([^)]+?)\)/g, '<a href="$2" target="_blank" rel="noopener noreferrer">$1</a>')

    // Convert lines starting with - to list items
    html = html.replace(/(?:^|\n)- (.+)/g, '\n<li>$1</li>')
    // Wrap consecutive <li> in <ul>
    html = html.replace(/((?:<li>.*?<\/li>\s*)+)/g, '<ul>$1</ul>')

    // Convert double newlines to paragraph breaks
    html = html.replace(/\n\n+/g, '</p><p>')
    // Convert single newlines to <br>
    html = html.replace(/\n/g, '<br>')
    // Wrap in <p> tags
    html = `<p>${html}</p>`
    // Clean up empty paragraphs
    html = html.replace(/<p>\s*<\/p>/g, '')

    return DOMPurify.sanitize(html, {
      ALLOWED_TAGS: ['br', 'i', 'b', 'em', 'strong', 'p', 'a', 'ul', 'li', 'h4'],
      ALLOWED_ATTR: ['href', 'target', 'rel'],
      KEEP_CONTENT: true,
    })
  }

  /**
   * Sanitize Wikipedia HTML content.
   * Rewrites relative links, strips edit buttons, template artifacts, and infoboxes.
   *
   * @param html - Raw Wikipedia HTML
   * @param options.wikipediaUrl - Full Wikipedia article URL for anchor link rewriting
   * @param options.stripTopHeading - Remove top-level h2 elements (default: true)
   */
  const sanitizeWikipediaHtml = (html: string, options: { wikipediaUrl?: string; stripTopHeading?: boolean } = {}) => {
    const { wikipediaUrl, stripTopHeading = true } = options

    // Rewrite relative Wikipedia links to absolute URLs
    let processed = html.replace(/href="\/wiki\//g, 'href="https://en.wikipedia.org/wiki/')
    processed = processed.replace(/href="\/w\//g, 'href="https://en.wikipedia.org/w/')

    // Rewrite same-page anchor links to point to the Wikipedia article
    if (wikipediaUrl) {
      processed = processed.replace(/href="#/g, `href="${wikipediaUrl}#`)
    }

    // Strip infobox tables
    processed = processed.replace(/<table[^>]*class="[^"]*infobox[^"]*"[^>]*>[\s\S]*?<\/table>/gi, '')

    // Strip ambox tables (message boxes like "translate from Japanese" notices)
    processed = processed.replace(/<table[^>]*class="[^"]*ambox[^"]*"[^>]*>[\s\S]*?<\/table>/gi, '')

    // Strip cite error messages (class-based)
    processed = processed.replace(/<span[^>]*class="[^"]*mw-ext-cite-error[^"]*"[^>]*>[\s\S]*?<\/span>/gi, '')

    // Strip Wikipedia error messages about missing templates
    processed = processed.replace(/<li[^>]*>.*?references will not show.*?<\/li>/gi, '')
    processed = processed.replace(/<div[^>]*class="[^"]*mw-references-wrap[^"]*"[^>]*>[\s\S]*?<\/div>/gi, '')

    // Strip Cite error paragraphs/list items
    processed = processed.replace(/<li[^>]*>.*?Cite error.*?<\/li>/gi, '')
    processed = processed.replace(/<p[^>]*>.*?Cite error.*?<\/p>/gi, '')

    // Strip empty paragraphs
    processed = processed.replace(/<p>\s*<br\s*\/?>\s*<\/p>/gi, '')

    // Strip unrendered Wikipedia template artifacts
    processed = processed.replace(/\{\{[^{}]*(?:\{[^{}]*(?:\{[^{}]*\}[^{}]*)?\}[^{}]*)*\}\}/g, '')

    // Strip any remaining orphaned template error text
    processed = processed.replace(/\(see the help page\)\.?/g, '')

    // Strip Wikipedia "translate from Japanese" notice boilerplate
    processed = processed.replace(
      /You can help expand this article with text translated from the corresponding article in Japanese\.[\s\S]*?For more guidance, see Wikipedia:Translation\./g,
      '',
    )

    // Production section names — matches the Go scraper's list.
    // H2 headings whose text matches these are redundant (the card title already
    // says "Production Notes") and get stripped. H2s with OTHER text are parent
    // context headings injected by the scraper (e.g. "Anime film", "Television
    // series") and must be kept so readers know which adaptation the notes cover.
    const productionHeadingNames = new Set([
      'production',
      'development',
      'production and development',
      'production notes',
      'development and production',
      'production and release',
      'development and release',
      'creation and conception',
      'publication and conception',
      'production and broadcasting',
      'production and publication',
      'concept and creation',
      'background and release',
      'background and development',
      'background and production',
      'conception and development',
      'creation and development',
      'creation and release',
      'concept and development',
      'concept and design',
      'conception and creation',
      'creation and design',
      'production and style',
      'production and themes',
      'writing and production',
      'airing and production',
      'production background',
      'production and filming',
      'production and broadcast',
      'production overview and history',
      'inspiration and concept',
      'background and writing',
      'creation and publication history',
      'background and creation',
      'background and inspiration',
      'background and premise',
      'background and promotion',
      'production and distribution',
      'production history',
      'production and reception',
      'release and production',
      'recording and production',
      'production and cult status',
      'production and promotion',
      'production and main cast',
      'production and media',
      'episodes and production details',
      'production and release notes',
      'staff and production notes',
      'staff & production notes',
      'historical background and production',
      'extra production information',
      'conception and design',
      'conception and voice',
      'preproduction',
      'post production',
      'origin and development',
      'development and publication',
      'development and releases',
      'creation and history',
      'publication and creation',
      'design and development',
      'history and publication',
      'production note',
      'conception',
    ])

    // Strip [edit] sections and optionally production heading H2s
    DOMPurify.addHook('beforeSanitizeElements', node => {
      if (node instanceof Element) {
        if (node.classList?.contains('mw-editsection')) {
          node.parentNode?.removeChild(node)
        }
        if (stripTopHeading && node.tagName === 'H2') {
          const text = (node.textContent || '').trim().toLowerCase()
          if (productionHeadingNames.has(text)) {
            node.parentNode?.removeChild(node)
          }
        }
      }
    })

    // Make all links open in a new tab
    DOMPurify.addHook('afterSanitizeAttributes', node => {
      if (node.tagName === 'A' && node.getAttribute('href')) {
        node.setAttribute('target', '_blank')
        node.setAttribute('rel', 'noopener noreferrer')
      }
    })

    const result = DOMPurify.sanitize(processed, {
      ALLOWED_TAGS: [
        'p',
        'br',
        'b',
        'i',
        'em',
        'strong',
        'ul',
        'ol',
        'li',
        'h2',
        'h3',
        'h4',
        'a',
        'span',
        'sup',
        'sub',
        'blockquote',
        'cite',
        'table',
        'thead',
        'tbody',
        'tr',
        'th',
        'td',
        'caption',
        'dl',
        'dt',
        'dd',
      ],
      ALLOWED_ATTR: ['href', 'title', 'class', 'target', 'rel'],
      KEEP_CONTENT: true,
      ADD_ATTR: ['target'],
      FORBID_TAGS: ['script', 'style', 'iframe', 'object', 'embed', 'form', 'input'],
    })

    DOMPurify.removeAllHooks()
    return result
  }

  return {
    sanitizeDescription,
    sanitizeBio,
    sanitizeWikipediaHtml,
  }
}
