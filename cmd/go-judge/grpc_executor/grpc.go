package grpcexecutor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/criyle/go-judge/cmd/go-judge/model"
	"github.com/criyle/go-judge/envexec"
	"github.com/criyle/go-judge/filestore"
	"github.com/criyle/go-judge/pb"
	"github.com/criyle/go-judge/worker"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

// New creates grpc executor server
func New(worker worker.Worker, fs filestore.FileStore, srcPrefix []string, tickInterval time.Duration, logger *zap.Logger) pb.ExecutorServer {
	return &execServer{
		worker:       worker,
		tickInterval: tickInterval,
		fs:           fs,
		srcPrefix:    srcPrefix,
		logger:       logger,
	}
}

type execServer struct {
	pb.UnimplementedExecutorServer
	worker       worker.Worker
	tickInterval time.Duration
	fs           filestore.FileStore
	srcPrefix    []string
	logger       *zap.Logger
}

func (e *execServer) Exec(ctx context.Context, req *pb.Request) (*pb.Response, error) {
	r, err := convertPBRequest(req, e.srcPrefix)
	if err != nil {
		code := codes.InvalidArgument
		if errors.Is(err, worker.ErrFileNotFound) {
			code = codes.NotFound
		}
		return nil, status.Error(code, err.Error())
	}
	if ce := e.logger.Check(zap.DebugLevel, "request"); ce != nil {
		ce.Write(zap.String("body", fmt.Sprintf("%+v", r)))
	}
	rt := e.worker.Submit(ctx, r)
	if err := ctx.Err(); err != nil {
		rt.Discard()
		return nil, status.FromContextError(err).Err()
	}
	if ce := e.logger.Check(zap.DebugLevel, "response"); ce != nil {
		ce.Write(zap.String("body", fmt.Sprintf("%+v", rt)))
	}
	if rt.Error != nil {
		rt.Discard()
		code := codes.Internal
		if errors.Is(rt.Error, worker.ErrFileNotFound) {
			code = codes.NotFound
		} else if errors.Is(rt.Error, worker.ErrInvalidIdleLimit) {
			code = codes.InvalidArgument
		}
		return nil, status.Error(code, rt.Error.Error())
	}
	ret, err := model.ConvertResponse(rt, false)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	resp := convertPBResponse(ret)
	if err := ctx.Err(); err != nil {
		rt.DiscardCached()
		return nil, status.FromContextError(err).Err()
	}
	return resp, nil
}

func (e *execServer) FileList(c context.Context, n *emptypb.Empty) (*pb.FileListType, error) {
	return pb.FileListType_builder{
		FileIDs: e.fs.List(),
	}.Build(), nil
}

func (e *execServer) FileGet(c context.Context, f *pb.FileID) (*pb.FileContent, error) {
	name, file := e.fs.Get(f.GetFileID())
	if file == nil {
		return nil, status.Errorf(codes.NotFound, "file not found: %q", f.GetFileID())
	}
	r, err := envexec.FileToReader(file)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	defer r.Close()

	// gRPC's FileGet response is unary, so the complete file must be buffered
	// before it can be returned. Keep the configured gRPC message-size limit in
	// mind when choosing the maximum size of files exposed through this endpoint.
	content, err := io.ReadAll(r)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return pb.FileContent_builder{
		Name:    name,
		Content: content,
	}.Build(), nil
}

func (e *execServer) FileAdd(c context.Context, fc *pb.FileContent) (*pb.FileID, error) {
	f, err := e.fs.New()
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	defer func() {
		f.Close()
		if err != nil {
			os.Remove(f.Name())
		}
	}()

	if _, err = f.Write(fc.GetContent()); err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	fid, err := e.fs.Add(fc.GetName(), f.Name())
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return pb.FileID_builder{
		FileID: fid,
	}.Build(), nil
}

func (e *execServer) FileDelete(c context.Context, f *pb.FileID) (*emptypb.Empty, error) {
	ok := e.fs.Remove(f.GetFileID())
	if !ok {
		return nil, status.Errorf(codes.NotFound, "file id does not exist: %q", f.GetFileID())
	}
	return &emptypb.Empty{}, nil
}

func convertPBResponse(r model.Response) *pb.Response {
	results := make([]*pb.Response_Result, len(r.Results))
	for i, result := range r.Results {
		results[i] = convertPBResult(result)
	}
	return pb.Response_builder{
		RequestID: r.RequestID,
		Results:   results,
		Error:     r.ErrorMsg,
	}.Build()
}

func convertPBResult(r model.Result) *pb.Response_Result {
	return pb.Response_Result_builder{
		Status:     pb.Response_Result_StatusType(r.Status),
		ExitOrder:  int32(r.ExitOrder),
		ExitStatus: int32(r.ExitStatus),
		Error:      r.Error,
		Time:       r.Time,
		RunTime:    r.RunTime,
		Memory:     r.Memory,
		ProcPeak:   r.ProcPeak,
		Files:      r.Buffs,
		FileIDs:    r.FileIDs,
		FileError:  convertPBFileError(r.FileError),
	}.Build()
}

func convertPBFileError(fe []envexec.FileError) []*pb.Response_FileError {
	rt := make([]*pb.Response_FileError, 0, len(fe))
	for _, e := range fe {
		rt = append(rt, pb.Response_FileError_builder{
			Name:    e.Name,
			Type:    convertPBFileErrorType(e.Type),
			Message: e.Message,
		}.Build())
	}
	return rt
}

func convertPBFileErrorType(t envexec.FileErrorType) pb.Response_FileError_ErrorType {
	switch t {
	case envexec.ErrCopyInOpenFile:
		return pb.Response_FileError_CopyInOpenFile
	case envexec.ErrCopyInCreateDir, envexec.ErrCopyInCreateFile:
		return pb.Response_FileError_CopyInCreateFile
	case envexec.ErrCopyInCopyContent:
		return pb.Response_FileError_CopyInCopyContent
	case envexec.ErrCopyOutOpen:
		return pb.Response_FileError_CopyOutOpen
	case envexec.ErrCopyOutNotRegularFile:
		return pb.Response_FileError_CopyOutNotRegularFile
	case envexec.ErrCopyOutSizeExceeded:
		return pb.Response_FileError_CopyOutSizeExceeded
	case envexec.ErrCopyOutCreateFile:
		return pb.Response_FileError_CopyOutCreateFile
	case envexec.ErrCopyOutCopyContent:
		return pb.Response_FileError_CopyOutCopyContent
	case envexec.ErrCollectSizeExceeded:
		return pb.Response_FileError_CollectSizeExceeded
	case envexec.ErrSymlink:
		return pb.Response_FileError_Symlink
	default:
		return pb.Response_FileError_CopyInOpenFile
	}
}

func convertPBRequest(r *pb.Request, srcPrefix []string) (req *worker.Request, err error) {
	req = &worker.Request{
		IdleLimit:   time.Duration(r.GetIdleLimit()),
		RequestID:   r.GetRequestID(),
		Cmd:         make([]worker.Cmd, 0, len(r.GetCmd())),
		PipeMapping: make([]worker.PipeMap, len(r.GetPipeMapping())),
	}
	for _, c := range r.GetCmd() {
		cm, err := convertPBCmd(c, srcPrefix)
		if err != nil {
			return nil, err
		}
		req.Cmd = append(req.Cmd, cm)
	}
	for i, p := range r.GetPipeMapping() {
		req.PipeMapping[i] = convertPBPipeMap(p)
		if err := model.ValidatePipeMapping(req.PipeMapping[i], i, len(req.Cmd)); err != nil {
			return nil, err
		}
	}
	return req, nil
}

func convertPBPipeMap(p *pb.Request_PipeMap) worker.PipeMap {
	return worker.PipeMap{
		In:              convertPBPipeIndex(p.GetIn()),
		Out:             convertPBPipeIndex(p.GetOut()),
		Proxy:           p.GetProxy(),
		Name:            p.GetName(),
		Limit:           worker.Size(p.GetMax()),
		TransferLimit:   worker.Size(p.GetTransferLimit()),
		DisableZeroCopy: p.GetDisableZeroCopy(),
	}
}

func convertPBPipeIndex(p *pb.Request_PipeMap_PipeIndex) worker.PipeIndex {
	return worker.PipeIndex{Index: int(p.GetIndex()), Fd: int(p.GetFd())}
}

func convertPBCmd(c *pb.Request_CmdType, srcPrefix []string) (cm worker.Cmd, err error) {
	cm = worker.Cmd{
		Args:              c.GetArgs(),
		Env:               c.GetEnv(),
		TTY:               c.GetTty(),
		CPULimit:          time.Duration(c.GetCpuTimeLimit()),
		ClockLimit:        time.Duration(c.GetClockTimeLimit()),
		MemoryLimit:       envexec.Size(c.GetMemoryLimit()),
		StackLimit:        envexec.Size(c.GetStackLimit()),
		ProcLimit:         c.GetProcLimit(),
		CPURateLimit:      c.GetCpuRateLimit(),
		CPUSetLimit:       c.GetCpuSetLimit(),
		DataSegmentLimit:  c.GetDataSegmentLimit(),
		AddressSpaceLimit: c.GetAddressSpaceLimit(),
		CopyOut:           convertCopyOut(c.GetCopyOut()),
		CopyOutCached:     convertCopyOut(c.GetCopyOutCached()),
		CopyOutMax:        c.GetCopyOutMax(),
		CopyOutTruncate:   c.GetCopyOutTruncate(),
		Symlinks:          c.GetSymlinks(),
	}
	for _, f := range c.GetFiles() {
		cf, err := convertPBFile(f, srcPrefix)
		if err != nil {
			return cm, err
		}
		cm.Files = append(cm.Files, cf)
	}
	if copyIn := c.GetCopyIn(); copyIn != nil {
		cm.CopyIn = make(map[string]worker.CmdFile)
		for k, f := range copyIn {
			cf, err := convertPBFile(f, srcPrefix)
			if err != nil {
				return cm, err
			}
			cm.CopyIn[k] = cf
		}
	}
	return cm, nil
}

func convertPBFile(c *pb.Request_File, srcPrefix []string) (worker.CmdFile, error) {
	switch c.WhichFile() {
	case 0:
		return nil, nil
	case pb.Request_File_Local_case:
		if err := model.ValidateSourcePath(c.GetLocal().GetSrc(), srcPrefix); err != nil {
			return nil, err
		}
		return &worker.LocalFile{Src: c.GetLocal().GetSrc()}, nil
	case pb.Request_File_Memory_case:
		return &worker.MemoryFile{Content: c.GetMemory().GetContent()}, nil
	case pb.Request_File_Cached_case:
		return &worker.CachedFile{FileID: c.GetCached().GetFileID()}, nil
	case pb.Request_File_Pipe_case:
		return &worker.Collector{Name: c.GetPipe().GetName(), Max: envexec.Size(c.GetPipe().GetMax()), Pipe: c.GetPipe().GetPipe()}, nil
	}
	return nil, fmt.Errorf("request file type not supported: %T", c)
}

func convertCopyOut(copyOut []*pb.Request_CmdCopyOutFile) []worker.CmdCopyOutFile {
	rt := make([]worker.CmdCopyOutFile, 0, len(copyOut))
	for _, n := range copyOut {
		rt = append(rt, worker.CmdCopyOutFile{
			Name:     n.GetName(),
			Optional: n.GetOptional(),
		})
	}
	return rt
}
