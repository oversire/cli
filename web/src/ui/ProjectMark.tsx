type Props = { name: string; hue: string; image?: string | undefined; emoji?: string | undefined }

// hue is a CSS color. image is an object URL. An emoji takes the place of the first letter.
export function ProjectMark({ name, hue, image, emoji }: Props) {
  return (
    <span class="pj" role="img" aria-label={name} title={name} style={{ '--h': hue }}>
      {image ? <img src={image} alt="" /> : (emoji ?? name.charAt(0).toUpperCase())}
    </span>
  )
}
