// hue is a CSS color. image is an object URL.
export function ProjectMark({ name, hue, image }: { name: string; hue: string; image?: string | undefined }) {
  return (
    <span class="pj" role="img" aria-label={name} title={name} style={{ '--h': hue }}>
      {image ? <img src={image} alt="" /> : name.charAt(0).toUpperCase()}
    </span>
  )
}
