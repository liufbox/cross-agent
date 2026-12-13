package team

type Request struct {
	Op        string `json:"op,omitempty"`
	Project   string `json:"project,omitempty"`
	Platform  string `json:"platform,omitempty"`
	Native    string `json:"native,omitempty"`
	Secret    string `json:"secret,omitempty"`
	Alias     string `json:"alias,omitempty"`
	Role      string `json:"role,omitempty"`
	Peer      string `json:"peer,omitempty"`
	Target    string `json:"target,omitempty"`
	Text      string `json:"text,omitempty"`
	ID        string `json:"id,omitempty"`
	Ref       string `json:"ref,omitempty"`
	Query     string `json:"query,omitempty"`
	Route     string `json:"route,omitempty"`
	Digest    string `json:"digest,omitempty"`
	State     string `json:"state,omitempty"`
	Challenge string `json:"challenge,omitempty"`
	Cursor    string `json:"cursor,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

type Member struct {
	ID       string `json:"id,omitempty"`
	Project  string `json:"project,omitempty"`
	Platform string `json:"platform,omitempty"`
	Alias    string `json:"alias,omitempty"`
	Role     string `json:"role,omitempty"`
	Peer     string `json:"peer,omitempty"`
	State    string `json:"state,omitempty"`
	Main     bool   `json:"main,omitempty"`
}

type Response struct {
	Project   string           `json:"project,omitempty"`
	Name      string           `json:"name,omitempty"`
	ID        string           `json:"id,omitempty"`
	Route     string           `json:"route,omitempty"`
	State     string           `json:"state,omitempty"`
	Target    string           `json:"target,omitempty"`
	Peer      string           `json:"peer,omitempty"`
	Challenge string           `json:"challenge,omitempty"`
	Cursor    string           `json:"cursor,omitempty"`
	Version   int64            `json:"version,omitempty"`
	Warning   string           `json:"warning,omitempty"`
	Self      Member           `json:"self,omitempty"`
	Members   []Member         `json:"members,omitempty"`
	Messages  []Message        `json:"messages,omitempty"`
	Counts    map[string]int64 `json:"counts,omitempty"`
}

type Message struct {
	ID    string `json:"id,omitempty"`
	From  string `json:"from,omitempty"`
	To    string `json:"to,omitempty"`
	Route string `json:"route,omitempty"`
	Text  string `json:"text,omitempty"`
	State string `json:"state,omitempty"`
	Ref   string `json:"ref,omitempty"`
	Seq   int64  `json:"seq,omitempty"`
}
