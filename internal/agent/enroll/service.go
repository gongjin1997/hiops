package enroll

import (
	"hiops/internal/agentproto"
)

const ProfileFile = enrollmentProfileFile

type Profile = enrollmentProfile

func ReadTicketForTest(path string, input interface{ Read([]byte) (int, error) }, allowHTTP bool) (agentproto.EnrollTicket, error) {
	return readTicket(path, input, allowHTTP)
}
