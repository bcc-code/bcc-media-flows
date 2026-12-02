package transcribe

import (
	"errors"

	"github.com/bcc-code/bcc-media-flows/common"
	"github.com/bcc-code/bcc-media-flows/utils"
)

func MergeTranscripts(input common.MergeInput) (*Transcription, error) {
	mergedTranscription := &Transcription{
		Language: "no",
		Text:     "",
		Segments: []Segment{},
	}

	var errs []error
	startAt := 0.0
	for _, mi := range input.Items {
		transcription := &Transcription{}
		err := utils.JsonFileToStruct(mi.Path.Local(), transcription)
		if err != nil {
			errs = append(errs, err)
			continue
		}

		for _, segment := range transcription.Segments {
			// Ignore segments that are before the start of the cut
			if segment.Start < mi.Start {
				continue
			}

			// Ignore segments that are after the end of the cut
			if segment.Start > mi.End {
				break
			}

			segment.Start -= mi.Start
			segment.End -= mi.Start

			// Offset the start and end of the segment by duration of the previous cuts
			segment.Start += startAt
			segment.End += startAt

			var words []Word
			for _, word := range segment.Words {
				word.Start -= mi.Start
				word.End -= mi.Start

				word.Start += startAt
				word.End += startAt
				words = append(words, word)
			}

			segment.Words = words

			mergedTranscription.Segments = append(mergedTranscription.Segments, segment)
			mergedTranscription.Text += segment.Text + " "
		}

		startAt += mi.End - mi.Start
	}

	// These were collected and then dropped, so an unreadable input file silently
	// produced a merged transcript missing that whole cut.
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	return mergedTranscription, nil
}
