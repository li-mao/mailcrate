package service

import "strings"

// ProtocolConfig is the application-wide mailbox protocol endpoint pair.
type ProtocolConfig struct {
	SMTPHostname string
	IMAPHostname string
	SMTPPort     int
	IMAPPort     int
}

func validProtocolConfig(configuration ProtocolConfig) bool {
	return configuration.SMTPHostname == strings.TrimSpace(configuration.SMTPHostname) &&
		configuration.IMAPHostname == strings.TrimSpace(configuration.IMAPHostname) &&
		validProtocolHostname(configuration.SMTPHostname) &&
		validProtocolHostname(configuration.IMAPHostname)
}

func validProtocolHostname(hostname string) bool {
	if hostname == "" || len(hostname) > 253 {
		return false
	}
	for _, label := range strings.Split(hostname, ".") {
		if label == "" || len(label) > 63 || !asciiLetterOrDigit(label[0]) || !asciiLetterOrDigit(label[len(label)-1]) {
			return false
		}
		for index := 1; index < len(label)-1; index++ {
			if !asciiLetterOrDigit(label[index]) && label[index] != '-' {
				return false
			}
		}
	}
	return true
}

func asciiLetterOrDigit(character byte) bool {
	return (character >= 'a' && character <= 'z') ||
		(character >= 'A' && character <= 'Z') ||
		(character >= '0' && character <= '9')
}
