package enroll

import (
	"os"

	"hiops/internal/agentproto"
)

const ProfileFile = enrollmentProfileFile

type Profile = enrollmentProfile

func ReadTicket(path string, input *os.File, allowHTTP bool) (agentproto.EnrollTicket, error) {
	return readTicket(path, input, allowHTTP)
}

func ReadTicketReader(path string, input interface{ Read([]byte) (int, error) }, allowHTTP bool) (agentproto.EnrollTicket, error) {
	return readTicket(path, input, allowHTTP)
}
