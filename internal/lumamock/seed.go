package lumamock

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// The synthetic calendar. Every person here is made up (Test Member NN, example.com); no real member data
// is used. The Community tier's questions and options are the production questionnaire
// (data/community-tier-questions.json, questions.go); tag names follow the tagging taxonomy, so Orbit's
// tagging runs against it as it would against Luma.

// CommunityTierID is the mock's Community tier: staging's LUMA_COMMUNITY_TIER_ID.
const CommunityTierID = "calmemtier-mock-community"

// The real Community tier's question IDs, which Orbit's tagging matches on.
const (
	qGender     = "9wix9hco"
	qUniversity = "2ariqd6m"
	qGraduation = "3sktiffj"
	qProgramme  = "imcjrjsp"
	qInterests  = "gnkczeuz"
)

// The tag definitions' order: a definition's ID is its position (tag-mock-NN), and tests and staging
// data use those IDs, so these lists only ever grow at the end of the definitions (see seed). The
// questionnaire's own order is the fixture's.
var (
	universities = []string{
		"KTH Royal Institute of Technology", "Stockholm University", "Stockholm School of Economics", "Uppsala University",
		"Chalmers University of Technology", "Karolinska Institutet", "Linköping University", "Lund University",
		"Not Enrolled in a University", "Other University", "Yrkeshögskola",
	}
	graduationYears = []string{"2026", "2027", "2028", "2029", "2030", "2031", "2032", "2033", "2034", "Already Graduated"}
	genders         = []string{"Male", "Female", "Other"}
	interests       = []string{
		"Machine Learning", "Startups & Venture Creation", "Robotics & Autonomous Systems", "Data Science & Big Data Infrastructure",
		"AI Research & Theoretical ML", "Venture Capital & Private Equity", "Computer Vision & Graphics",
		"Quantitative Finance & Investment", "Embedded Systems & Edge AI", "Cybersecurity & AI Safety Engineering",
		"Natural Language Processing", "Bioinformatics & Computational Biology",
	}
	// Every field in Orbit's taxonomy, so every tag a member needs has a definition.
	fields = []string{
		"AI / Data", "Architecture / Urban Planning", "Biotech / Health / Medical", "Business / Management / Entrepreneurship",
		"Chemistry / Chemical Engineering", "Civil / Built Environment / Real Estate", "Computer Science / Software", "Cybersecurity",
		"Design / HCI / Media", "Education", "Electrical / Electronics / ICT", "Energy", "Environment / Sustainability",
		"Foundation / Preparatory", "Industrial / Production", "Materials / Physics / Nanotechnology", "Mathematics",
		"Mechanical / Mechatronics / Robotics", "Other / Interdisciplinary", "Transport / Mobility / Aerospace / Maritime",
	}
)

const (
	kth  = "KTH Royal Institute of Technology"
	su   = "Stockholm University"
	csE  = "Degree Programme in Computer Science and Engineering"
	ml   = "Master's Programme, Machine Learning"
	iem  = "Degree Programme in Industrial Engineering and Management"
	med  = "Bachelor's Programme in Medical Informatics"
	ee   = "Degree Programme in Electrical Engineering"
	scr  = "Master's Programme, Systems, Control and Robotics"
	ict  = "Bachelor's Programme in Information and Communication Technology"
	nlp  = "Natural Language Processing"
	mlI  = "Machine Learning"
	miss = "Profile: Missing registration data"
)

type tier struct {
	id, name        string
	requireApproval bool
	questions       []question
}

type question struct {
	id, label, kind string
	options         []string
	multiple        bool
	required        bool
}

func (t tier) wire() map[string]any {
	qs := make([]map[string]any, len(t.questions))
	for i, q := range t.questions {
		w := map[string]any{"id": q.id, "label": q.label, "question_type": q.kind, "required": q.required}
		if q.kind == "select" {
			w["options"] = q.options
			w["multiple"] = q.multiple
		}
		qs[i] = w
	}
	return map[string]any{
		"id": t.id, "name": t.name, "description": nil,
		"access_info":            map[string]any{"type": "free", "require_approval": t.requireApproval},
		"registration_questions": qs,
	}
}

type tagDef struct{ id, name, color string }

type answer struct {
	questionID, label, kind string
	value                   any // a string for single choice and text, a list for multiple choice
}

type contact struct {
	id, userID, name, email string
	createdAt               time.Time
	status, tierID          string
	answers                 []answer
	tagIDs                  []string
	// hidden contacts are left out of contacts/list, as Luma leaves out some unsubscribed people.
	hidden bool
}

func (c contact) wire(defs []tagDef) map[string]any {
	answers := make([]map[string]any, len(c.answers))
	for i, a := range c.answers {
		// Live Luma sends the answer under both "value" (its documented field) and "answer", and marks
		// multiple-choice ones with "multiple".
		w := map[string]any{"question_id": a.questionID, "label": a.label, "question_type": a.kind, "value": a.value, "answer": a.value}
		if _, list := a.value.([]string); list {
			w["multiple"] = true
		}
		answers[i] = w
	}
	tags := []map[string]string{}
	for _, id := range c.tagIDs {
		for _, d := range defs {
			if d.id == id {
				tags = append(tags, map[string]string{"id": d.id, "name": d.name})
			}
		}
	}
	// Contacts added through members/add have no name: the endpoint takes none.
	var name, first, last any
	if c.name != "" {
		name, first, last = c.name, "Test", strings.TrimPrefix(c.name, "Test ")
	}
	var membership any
	if c.tierID != "" {
		membership = map[string]any{"status": c.status, "calendar_membership_tier_id": c.tierID, "registration_answers": answers}
	}
	return map[string]any{
		"id": c.id, "user_id": c.userID, "name": name, "first_name": first, "last_name": last,
		"email": c.email, "created_at": c.createdAt.Format(time.RFC3339), "tags": tags,
		"membership": membership,
	}
}

// person is one synthetic member: answers (empty strings mean unanswered) and the tags they carry now.
type person struct {
	status, tier string
	uni          []string
	grad, prog   string
	gender       string
	interests    []string
	extra        []answer // other answers, e.g. text answers to old questions
	tags         []string
}

func seed() ([]contact, []tagDef, []tier) {
	questions, err := communityQuestions()
	if err != nil {
		panic("lumamock: " + err.Error())
	}
	community := tier{id: CommunityTierID, name: "Community", questions: questions}
	members := tier{id: "calmemtier-mock-members", name: "Members", requireApproval: true, questions: []question{
		{"mockteam1", "Team?", "select", []string{"IT", "Growth", "Business"}, false, true},
	}}

	var defs []tagDef
	addDefs := func(prefix, color string, values []string) {
		for _, v := range values {
			defs = append(defs, tagDef{name: prefix + v, color: color})
		}
	}
	addDefs("University: ", "orange", universities)
	addDefs("Graduation: ", "green", append(slices.Clone(graduationYears[:len(graduationYears)-1]), "Alumni"))
	addDefs("Field: ", "purple", fields)
	addDefs("Gender: ", "yellow", genders)
	addDefs("Interest: ", "cranberry", interests)
	addDefs("", "red", []string{miss})
	addDefs("", "blue", []string{"Event Submitter", "VIP Speaker"}) // unmanaged: the sync must leave them
	// Options the questionnaire has gained since (Södertörn University) go last, so no tag ID above moves
	// and a member who picks one has a tag to get.
	newer := func(prefix, color string, options []string) {
		for _, o := range options {
			if !slices.ContainsFunc(defs, func(d tagDef) bool { return d.name == prefix+o }) {
				defs = append(defs, tagDef{name: prefix + o, color: color})
			}
		}
	}
	newer("University: ", "orange", optionsOf(questions, qUniversity))
	newer("Gender: ", "yellow", optionsOf(questions, qGender))
	newer("Interest: ", "cranberry", optionsOf(questions, qInterests))
	for i := range defs {
		defs[i].id = fmt.Sprintf("tag-mock-%02d", i+1)
	}
	idOf := func(name string) string {
		for _, d := range defs {
			if d.name == name {
				return d.id
			}
		}
		panic("lumamock: no tag definition " + name)
	}

	approved, c := "approved", CommunityTierID
	people := []person{
		// 01–06: complete answers, tags already correct (01 and 05 also carry an unmanaged tag).
		{approved, c, []string{kth}, "2027", csE, "Male", []string{mlI, nlp},
			nil, []string{"University: " + kth, "Graduation: 2027", "Field: Computer Science / Software", "Gender: Male", "Interest: " + mlI, "Interest: " + nlp, "Event Submitter"}},
		{approved, c, []string{kth, su}, "2028", ml, "Female", []string{mlI, "Computer Vision & Graphics"},
			nil, []string{"University: " + kth, "University: " + su, "Graduation: 2028", "Field: AI / Data", "Field: Computer Science / Software", "Gender: Female", "Interest: " + mlI, "Interest: Computer Vision & Graphics"}},
		{approved, c, []string{"Stockholm School of Economics"}, "Already Graduated", iem, "Male", []string{"Startups & Venture Creation", "Venture Capital & Private Equity"},
			nil, []string{"University: Stockholm School of Economics", "Graduation: Alumni", "Field: Industrial / Production", "Field: Business / Management / Entrepreneurship", "Gender: Male", "Interest: Startups & Venture Creation", "Interest: Venture Capital & Private Equity"}},
		{approved, c, []string{"Uppsala University"}, "2026", med, "Female", []string{"Bioinformatics & Computational Biology"},
			nil, []string{"University: Uppsala University", "Graduation: 2026", "Field: Biotech / Health / Medical", "Field: Computer Science / Software", "Gender: Female", "Interest: Bioinformatics & Computational Biology"}},
		{approved, c, []string{kth}, "2029", ee, "Other", []string{"Embedded Systems & Edge AI"},
			nil, []string{"University: " + kth, "Graduation: 2029", "Field: Electrical / Electronics / ICT", "Gender: Other", "Interest: Embedded Systems & Edge AI", "VIP Speaker"}},
		{approved, c, []string{kth}, "2030", scr, "Male", []string{"Robotics & Autonomous Systems"},
			nil, []string{"University: " + kth, "Graduation: 2030", "Field: Mechanical / Mechatronics / Robotics", "Field: Electrical / Electronics / ICT", "Gender: Male", "Interest: Robotics & Autonomous Systems"}},

		// 07–10: tags that are wrong: a stale year, a changed gender and a dropped interest, the
		// historical marker after answering, a university no longer chosen.
		{approved, c, []string{kth}, "2027", csE, "Female", []string{mlI},
			nil, []string{"University: " + kth, "Graduation: 2026", "Field: Computer Science / Software", "Gender: Female", "Interest: " + mlI}},
		{approved, c, []string{kth}, "2028", ict, "Female", []string{"Data Science & Big Data Infrastructure"},
			nil, []string{"University: " + kth, "Graduation: 2028", "Field: Electrical / Electronics / ICT", "Gender: Male", "Interest: Data Science & Big Data Infrastructure", "Interest: Cybersecurity & AI Safety Engineering"}},
		{approved, c, []string{su}, "2027", csE, "Male", []string{nlp}, nil, []string{miss}},
		{approved, c, []string{kth}, "2029", ee, "Female", []string{"Robotics & Autonomous Systems"},
			nil, []string{"University: " + kth, "University: " + su, "Graduation: 2029", "Field: Electrical / Electronics / ICT", "Gender: Female", "Interest: Robotics & Autonomous Systems"}},

		// 11–19: new members without managed tags yet, covering the taxonomy: interdisciplinary
		// programmes, Alumni, an old programme name, an unknown programme, several universities.
		{approved, c, []string{kth}, "2026", csE, "Male", []string{mlI}, nil, nil},
		{approved, c, []string{su}, "2027", ml, "Female", []string{nlp, mlI}, nil, nil},
		{approved, c, []string{"Stockholm School of Economics"}, "2028", iem, "Other", []string{"Startups & Venture Creation", "Quantitative Finance & Investment"}, nil, nil},
		{approved, c, []string{"Uppsala University"}, "Already Graduated", med, "Female", []string{"Bioinformatics & Computational Biology"}, nil, nil},
		{approved, c, []string{kth}, "2030", scr, "Male", []string{"Robotics & Autonomous Systems", "Embedded Systems & Edge AI"}, nil, []string{"Event Submitter"}},
		{approved, c, []string{"Chalmers University of Technology"}, "2029", ict, "Male", []string{"AI Research & Theoretical ML"}, nil, nil},
		{approved, c, []string{kth}, "2027", "Degree Progr. in Civil Engineering", "Female", []string{"Data Science & Big Data Infrastructure"}, nil, nil},
		{approved, c, []string{kth}, "2028", "A programme not in the list", "Male", []string{mlI}, nil, nil},
		{approved, c, []string{kth, "Karolinska Institutet"}, "2026", med, "Female", []string{"Bioinformatics & Computational Biology", mlI, "Computer Vision & Graphics"}, nil, nil},

		// 20–22: joined before the registration form: no answers (20 already marked), or only a text
		// answer to a question the tier no longer has.
		{approved, c, nil, "", "", "", nil, nil, []string{miss}},
		{approved, c, nil, "", "", "", nil, nil, nil},
		{approved, c, nil, "", "", "", nil, []answer{{"oldtext01", "About you", "text", "Interested in AI"}}, nil},

		// 23–25: not approved Community members: pending, declined (with tags that must stay as they
		// are), and an approved member of another tier. luma-service never returns them.
		{"pending", c, []string{kth}, "2027", csE, "Male", []string{mlI}, nil, nil},
		{"declined", c, []string{kth}, "2027", csE, "Male", []string{mlI}, nil, []string{"Graduation: 2026", "Event Submitter"}},
		{approved, members.id, nil, "", "", "", nil, []answer{{"mockteam1", "Team?", "select", "Growth"}}, nil},

		// 26–27: the newer University options.
		{approved, c, []string{"Not Enrolled in a University", "Other University"}, "2031", csE, "Other", []string{"Quantitative Finance & Investment"}, nil, nil},
		{approved, c, []string{"Yrkeshögskola"}, "2032", ict, "Male", []string{"Cybersecurity & AI Safety Engineering"}, nil, nil},
	}

	base := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	contacts := make([]contact, len(people))
	for i, p := range people {
		n := i + 1
		ct := contact{
			id: fmt.Sprintf("cont-mock-%02d", n), userID: fmt.Sprintf("usr-mock-%02d", n),
			name: fmt.Sprintf("Test Member %02d", n), email: fmt.Sprintf("member%02d@example.com", n),
			createdAt: base.Add(time.Duration(n) * 24 * time.Hour), status: p.status, tierID: p.tier,
		}
		if p.gender != "" {
			ct.answers = append(ct.answers,
				answer{qGender, "Gender", "select", p.gender},
				answer{qUniversity, "University", "select", p.uni},
				answer{qGraduation, "Expected graduation year", "select", p.grad},
				answer{qProgramme, "Programme", "select", p.prog},
				answer{qInterests, "Areas of interest", "select", p.interests},
			)
		}
		ct.answers = append(ct.answers, p.extra...)
		for _, t := range p.tags {
			ct.tagIDs = append(ct.tagIDs, idOf(t))
		}
		contacts[i] = ct
	}
	return contacts, defs, []tier{members, community}
}
