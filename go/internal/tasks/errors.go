package tasks

import "errors"

// NoScrapeTasksError mirrors tasks.NoScrapeTasksError: the scan completed
// normally but found no eligible video files.
type NoScrapeTasksError struct {
	Message string
}

func (e *NoScrapeTasksError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// AllScrapedError mirrors tasks.AllScrapedError (a NoScrapeTasksError subclass).
type AllScrapedError struct {
	Message string
}

func (e *AllScrapedError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// IsNoScrapeTasks reports whether err is a NoScrapeTasksError/AllScrapedError.
func IsNoScrapeTasks(err error) bool {
	if err == nil {
		return false
	}
	var noTasks *NoScrapeTasksError
	var allScraped *AllScrapedError
	return errors.As(err, &noTasks) || errors.As(err, &allScraped)
}
