// Generated from contract/schema/problem.json by "go test ./web -run TestWireTypes -update". Do not edit.

export type Problem = {
  area: string
  host: string
  id: string
  message: string
  route: string
  since: string
  subject: string
}

export type ProblemsPage = {
  problems: Problem[]
}
