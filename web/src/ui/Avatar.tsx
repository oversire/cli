// The initials of a person or an agent. "Claude" gives "Cl", "Ada Lovelace" gives "AL".
export function Avatar({ name }: { name: string }) {
  const words = name.trim().split(/\s+/)
  const [first = '', second] = words
  const text = second ? `${first.charAt(0)}${second.charAt(0)}` : first.slice(0, 2)
  return (
    <span class="ava" role="img" aria-label={name} title={name}>
      {text}
    </span>
  )
}
