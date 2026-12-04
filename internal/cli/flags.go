package cli

import "github.com/spf13/pflag"

type passcodeFlags struct {
	passcode     string
	passcodeType string
	flags        *pflag.FlagSet
}

func (p *passcodeFlags) bind(fs *pflag.FlagSet, help string, typeHelp string) {
	p.flags = fs
	stringFlag(fs, &p.passcode, "passcode", "", "CODE", help)
	stringFlag(fs, &p.passcodeType, "passcode-type", "", "TYPE", typeHelp)
}

func (p *passcodeFlags) hasPasscode() bool {
	return p.flags != nil && p.flags.Changed("passcode")
}

func (p *passcodeFlags) hasType() bool {
	return p.flags != nil && p.flags.Changed("passcode-type")
}

type setupFlags struct {
	noSetup     bool
	noSetupPair bool
	noSetupAPI  bool
}

func (s *setupFlags) bindSteps(fs *pflag.FlagSet) {
	fs.BoolVar(&s.noSetupPair, "no-setup-pair", false, t("flags.noSetupPair"))
	fs.BoolVar(&s.noSetupAPI, "no-setup-api", false, t("flags.noSetupAPI"))
}

func (s *setupFlags) bindAll(fs *pflag.FlagSet) {
	fs.BoolVar(&s.noSetup, "no-setup", false, t("flags.noSetup"))
	s.bindSteps(fs)
}

type sideloadFlags struct {
	device   string
	team     string
	passcode passcodeFlags
	nightly  bool
	force    bool
	setup    setupFlags
}

func (s *sideloadFlags) promptOptions() promptOptions {
	return promptOptions{
		device: s.device,
		team:   s.team,
	}
}
