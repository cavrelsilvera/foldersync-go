package core

// Times of day shown to people use the 12-hour clock. The log file keeps
// the 24-hour clock so its lines sort as text.
const (
	ClockLayout      = "3:04:05 PM"         // Activity and other second-exact times
	ShortClockLayout = "3:04 PM"            // a time of day
	DayClockLayout   = "2 Jan 3:04 PM"      // a recent day and time
	DateClockLayout  = "2 Jan 2006 3:04 PM" // a full date and time
)
